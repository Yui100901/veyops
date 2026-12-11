import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  NotFoundException,
  type OnModuleDestroy,
  type OnModuleInit,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import type { Selectable } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { MultiTargetExecutor } from '../../infrastructure/ssh/multi-target.executor';
import { SshExecutionError, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { AuditService } from '../audit/audit.service';
import type { CurrentUser } from '../auth/auth.decorators';
import { configurationTargets } from '../servers/configuration-targets';
import { sampleAllowed } from '../servers/configuration-probe-budget';
import {
  ConfigFileTransport,
  maxConfigFileBytes,
  validConfigFilePath,
  type FileReading,
  type ConfigFileValidation,
  type FileWriteResult,
} from '../servers/config-file-transport';
import { SystemSettingsService } from '../system/system-settings.service';
import { TaskHandlerRegistry } from '../tasks/task-handler.registry';
import { TasksService } from '../tasks/tasks.service';
import {
  terminalTaskStatuses,
  type TaskRecord,
  type TaskExecutionContext,
} from '../tasks/tasks.types';
import { lockTaskLease, TaskLeaseUnavailableError } from '../tasks/task-lease';
import { configFileDiff } from './config-file-diff';
import { openSource, protectSource, sourceDigest } from './config-file-source';
import type { ConfirmFileInput, FilePreviewInput } from './config-files.dto';

type Preview = Selectable<Database['config_file_previews']>;
type Frozen = { target: SshTarget; reading: Omit<FileReading, 'content'> };
type Change = Selectable<Database['config_file_changes']>;
const previewLifetime = 15 * 60_000;
const retryLifetime = 7 * 86400_000;
const terminal = new Set<string>(terminalTaskStatuses);
const refused: FileReading = { state: 'DENIED', digest: null, token: null };
const safeResultMessage: Record<FileWriteResult['status'], string> = {
  APPLIED: '已替换配置文件',
  RESTORED: '已恢复上一版',
  CONFLICT: '目标文件或身份与预览不一致',
  VALIDATION_FAILED: '暂存文件未通过校验',
  FAILED: '文件操作失败',
  UNKNOWN: '无法确认远端操作结果，请重新核对现场',
};
const ownership = (owner: string, user: CurrentUser) => {
  if (user.role !== 'ADMIN' && (user.role !== 'OPERATOR' || user.id !== owner))
    throw new ForbiddenException('仅管理员或原操作者可继续操作');
};
function checkedText(value: unknown): string {
  if (
    typeof value !== 'string' ||
    Buffer.byteLength(value, 'utf8') > maxConfigFileBytes ||
    Buffer.from(value).some(
      (byte) => (byte < 32 && ![9, 10, 12, 13].includes(byte)) || byte === 127,
    ) ||
    Buffer.from(value).toString('utf8') !== value
  )
    throw new BadRequestException('参考文件应为不超过 256 KiB 的 UTF-8 文本');
  return value;
}
function compared(reading: FileReading, digest: string) {
  return reading.state === 'PRESENT'
    ? reading.digest === digest
      ? 'SAME'
      : 'DIFFERENT'
    : reading.state;
}
function frozenHosts(row: Preview): Frozen[] {
  return JSON.parse(row.targets_json);
}
function sameSet(a: string[], b: string[]) {
  return a.length === b.length && new Set(a).size === a.length && a.every((id) => b.includes(id));
}
function mayHaveApplied(change: Change & { taskStatus: string; startedAt: number | null }) {
  return (
    change.result === 'APPLIED' ||
    change.result === 'UNKNOWN' ||
    (change.result === null && change.taskStatus === 'NEEDS_ATTENTION' && change.startedAt !== null)
  );
}

@Injectable()
export class ConfigFilesService implements OnModuleInit, OnModuleDestroy {
  private timer?: NodeJS.Timeout;
  constructor(
    private readonly database: DatabaseService,
    private readonly transport: ConfigFileTransport,
    private readonly tasks: TasksService,
    private readonly registry: TaskHandlerRegistry,
    private readonly executor: MultiTargetExecutor,
    private readonly settings: SystemSettingsService,
    private readonly audit: AuditService,
  ) {}
  onModuleInit() {
    this.registry.register({
      type: 'CONFIG_FILE',
      execute: (task, ctx) => this.execute(task, ctx),
    });
    if (process.env.WORKER_ENABLED !== 'false') this.startCleanup();
  }
  startCleanup() {
    if (this.timer) return;
    this.timer = setInterval(() => {
      void this.cleanup().catch(() => undefined);
    }, 300_000);
    this.timer.unref();
  }
  onModuleDestroy() {
    clearInterval(this.timer);
  }
  private async cleanup() {
    const db = this.database.db,
      now = Date.now();
    const expired = await db
      .selectFrom('config_file_previews')
      .select('id')
      .where('task_id', 'is', null)
      .where('expires_at', '<=', now)
      .orderBy('expires_at')
      .limit(100)
      .execute();
    if (expired.length)
      await db
        .deleteFrom('config_file_previews')
        .where(
          'id',
          'in',
          expired.map((r) => r.id),
        )
        .where('task_id', 'is', null)
        .where('expires_at', '<=', now)
        .execute();
    const old = db
      .selectFrom('config_file_previews as p')
      .innerJoin('tasks as t', 't.id', 'p.task_id')
      .select('p.id')
      .where('p.encrypted_source', 'is not', null)
      .where('t.finished_at', '<', now - retryLifetime)
      .where(({ not, exists, selectFrom }) =>
        not(
          exists(
            selectFrom('config_file_changes as c')
              .innerJoin('tasks as r', 'r.id', 'c.task_id')
              .select('c.id')
              .whereRef('c.preview_id', '=', 'p.id')
              .where('r.finished_at', 'is', null),
          ),
        ),
      )
      .orderBy('t.finished_at')
      .limit(100);
    await db
      .updateTable('config_file_previews')
      .set({ encrypted_source: null })
      .where('id', 'in', old)
      .execute();
  }
  private async read(target: SshTarget, path: string, content: boolean): Promise<FileReading> {
    if (!(await sampleAllowed(this.database.db, target, false))) return refused;
    let result: FileReading;
    try {
      result = await this.transport.read(target, path, content, AbortSignal.timeout(20_000));
    } catch {
      return { state: 'OFFLINE', digest: null, token: null };
    }
    return (await sampleAllowed(this.database.db, target, false)) ? result : refused;
  }
  async preview(input: FilePreviewInput, user: CurrentUser) {
    if (!validConfigFilePath(input.path)) throw new BadRequestException('请填写规范的绝对文件路径');
    if ((typeof input.content === 'string') === Boolean(input.referenceServerId))
      throw new BadRequestException('请选择一个参考文件或一台参考服务器');
    const { rows } = await configurationTargets(this.database.db, input, 1);
    if (!rows.length) throw new BadRequestException('目标组没有启用的服务器');
    const targets = rows.map(
      ({
        id,
        name,
        host,
        port,
        username,
        credentialId,
        credentialNonce,
        hostKeyFingerprint,
      }): SshTarget => ({
        id,
        name,
        host,
        port,
        username,
        credentialId,
        credentialNonce: credentialNonce ?? undefined,
        hostKeyFingerprint,
      }),
    );
    const reference = targets.find((t) => t.id === input.referenceServerId?.toLowerCase());
    if (input.referenceServerId && !reference)
      throw new BadRequestException('参考服务器必须在本次核对范围内');
    const source = reference ? await this.read(reference, input.path, true) : undefined;
    if (reference && (source?.state !== 'PRESENT' || typeof source.content !== 'string'))
      throw new ConflictException('参考机的文件无法读取，状态：' + (source?.state ?? 'ERROR'));
    const content = checkedText(source ? source.content : input.content),
      digest = sourceDigest(content);
    if (source && source.digest !== digest)
      throw new ConflictException('参考文件的内容与摘要不一致，请重新预览');
    const frozen: Frozen[] = [];
    const output: {
      serverId: string;
      name: string;
      state: ReturnType<typeof compared>;
      digest: string | null;
      diff?: ReturnType<typeof configFileDiff>;
    }[] = [];
    let next = 0;
    // Bound SSH reads and avoid retaining all hosts' cleartext files while producing the report.
    const scan = async () => {
      while (next < targets.length) {
        const i = next++,
          target = targets[i];
        const reading =
          reference?.id === target.id && source
            ? source
            : await this.read(target, input.path, !input.sensitive);
        const { content: previous, ...identity } = reading;
        frozen[i] = { target, reading: identity };
        const state = compared(reading, digest);
        output[i] = { serverId: target.id, name: target.name, state, digest: reading.digest };
        if (!input.sensitive && (state === 'DIFFERENT' || state === 'MISSING')) {
          if (previous !== undefined || state === 'MISSING')
            output[i].diff = configFileDiff(previous ?? '', content);
        }
      }
    };
    await Promise.all(Array.from({ length: Math.min(targets.length, 4) }, scan));
    const id = randomUUID(),
      createdAt = Date.now(),
      expiresAt = createdAt + previewLifetime;
    const groupId = input.groupId ?? null,
      referenceServerId = reference?.id ?? null;
    await this.cleanup();
    await this.database.db.transaction().execute(async (tx) => {
      await tx
        .insertInto('config_file_previews')
        .values({
          id,
          owner_id: user.id,
          created_at: createdAt,
          expires_at: expiresAt,
          path: input.path,
          sensitive: Number(input.sensitive),
          validation: input.validation,
          group_id: groupId,
          reference_server_id: referenceServerId,
          source_digest: digest,
          encrypted_source: protectSource(id, content),
          targets_json: JSON.stringify(frozen),
          task_id: null,
        })
        .execute();
      await this.audit.record(
        user.id,
        'config-file.preview',
        'config-file-preview',
        id,
        {
          path: input.path,
          sourceDigest: digest,
          serverIds: targets.map((t) => t.id),
          sensitive: input.sensitive,
        },
        tx,
      );
    });
    return {
      id,
      path: input.path,
      sensitive: input.sensitive,
      validation: input.validation,
      createdAt,
      expiresAt,
      sourceDigest: digest,
      referenceServerId,
      groupId,
      targets: output,
      taskId: null,
    };
  }
  private async previewRow(id: string) {
    const row = await this.database.db
      .selectFrom('config_file_previews')
      .selectAll()
      .where('id', '=', id)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('文件预览不存在或已过期');
    return row;
  }
  private async taskInput(targets: SshTarget[], restore: boolean) {
    const settings = await this.settings.get();
    const name = restore ? '恢复配置文件上一版' : '分发配置文件';
    return {
      type: 'CONFIG_FILE' as const,
      name,
      payload: {
        targets,
        steps: [{ key: 'config-file', name, command: '', timeout: 45 }],
        strategy: 'PARALLEL' as const,
        failurePolicy: 'CONTINUE' as const,
        maxParallel: settings.defaultMaxParallelTargets,
        timeout: 45,
      },
    };
  }
  async confirm(id: string, input: ConfirmFileInput, user: CurrentUser) {
    const row = await this.previewRow(id);
    ownership(row.owner_id, user);
    const hosts = frozenHosts(row).filter(({ target }) => input.serverIds.includes(target.id));
    if (
      !hosts.length ||
      !sameSet(
        input.serverIds,
        hosts.map((h) => h.target.id),
      )
    )
      throw new BadRequestException('请选择本次报告内的目标');
    for (const { reading } of hosts) {
      if (
        !reading.token ||
        !['DIFFERENT', 'MISSING'].includes(compared(reading, row.source_digest))
      )
        throw new ConflictException('只能对与参考不同或确认缺失的文件执行分发');
    }
    if (
      !sameSet(
        input.createServerIds,
        hosts.filter((h) => h.reading.state === 'MISSING').map((h) => h.target.id),
      )
    )
      throw new BadRequestException('请逐台确认需要创建的缺失文件');
    const taskInput = await this.taskInput(
      hosts.map((h) => h.target),
      false,
    );
    const taskId = await this.database.db.transaction().execute(async (tx) => {
      // Claim the preview before creating any task. Concurrent confirmations either return this exact
      // selection's task or fail explicitly; they never dispatch a second change.
      const claimed = await tx
        .updateTable('config_file_previews')
        .set({ task_id: id })
        .where('id', '=', id)
        .where('task_id', 'is', null)
        .where('expires_at', '>', Date.now())
        .returning('id')
        .executeTakeFirst();
      if (!claimed) {
        const prior = await tx
          .selectFrom('config_file_previews')
          .select('task_id')
          .where('id', '=', id)
          .executeTakeFirst();
        if (prior?.task_id) {
          const members = await tx
            .selectFrom('config_file_changes')
            .select('server_id')
            .where('task_id', '=', prior.task_id)
            .execute();
          if (
            sameSet(
              input.serverIds,
              members.map((r) => r.server_id),
            )
          )
            return prior.task_id;
        }
        throw new ConflictException('预览已过期或已按其他名单确认，请重新预览');
      }
      const taskId = await this.tasks.createInTransaction(tx, taskInput, user.id);
      await tx
        .updateTable('config_file_previews')
        .set({ task_id: taskId })
        .where('id', '=', id)
        .execute();
      await tx
        .insertInto('config_file_changes')
        .values(
          hosts.map(({ target }) => ({
            id: randomUUID(),
            task_id: taskId,
            preview_id: id,
            server_id: target.id,
            restore_of: null,
            result: null,
            restore_task_id: null,
          })),
        )
        .execute();
      await this.audit.record(
        user.id,
        'config-file.confirm',
        'task',
        taskId,
        {
          previewId: id,
          sourceDigest: row.source_digest,
          serverIds: input.serverIds,
          createServerIds: input.createServerIds,
          validation: row.validation,
        },
        tx,
      );
      return taskId;
    });
    return { taskId };
  }
  private async taskData(id: string) {
    const db = this.database.db;
    const parent = await db
      .selectFrom('tasks')
      .select(['status', 'created_by', 'finished_at'])
      .where('id', '=', id)
      .where('task_type', '=', 'CONFIG_FILE')
      .where('deleted_at', 'is', null)
      .executeTakeFirst();
    if (!parent) throw new NotFoundException('配置文件任务不存在');
    const changes = await db
      .selectFrom('config_file_changes as c')
      .innerJoin('task_targets as t', (j) =>
        j.onRef('t.task_id', '=', 'c.task_id').onRef('t.server_id', '=', 'c.server_id'),
      )
      .leftJoin('tasks as r', 'r.id', 'c.restore_task_id')
      .selectAll('c')
      .select([
        't.status as taskStatus',
        't.started_at as startedAt',
        't.server_name_snapshot as name',
        'r.status as restoreStatus',
      ])
      .where('c.task_id', '=', id)
      .orderBy('t.server_name_snapshot')
      .orderBy('c.server_id')
      .execute();
    if (!changes.length) throw new NotFoundException('配置文件任务没有可用记录');
    const preview = await this.previewRow(changes[0].preview_id);
    return { parent, changes, preview };
  }
  async detail(id: string, user: CurrentUser) {
    const { parent, changes, preview } = await this.taskData(id);
    const permitted =
      user.role === 'ADMIN' || (user.role === 'OPERATOR' && parent.created_by === user.id);
    const retryable = Boolean(
      preview.encrypted_source && Number(parent.finished_at) > Date.now() - retryLifetime,
    );
    const mode = changes[0].restore_of ? 'RESTORE' : 'APPLY';
    const targets = changes.map((c) => {
      const restored = c.restoreStatus === 'SUCCESS';
      const canRestore =
        permitted &&
        mode === 'APPLY' &&
        mayHaveApplied(c) &&
        terminal.has(parent.status) &&
        (!c.restore_task_id || (terminal.has(c.restoreStatus ?? '') && !restored));
      return {
        serverId: c.server_id,
        name: c.name,
        status: c.result ?? c.taskStatus,
        canRestore,
        restored,
        restoreTaskId: c.restore_task_id,
        canRetry:
          permitted &&
          mode === 'APPLY' &&
          terminal.has(parent.status) &&
          c.result !== 'APPLIED' &&
          !restored &&
          (!c.restore_task_id || terminal.has(c.restoreStatus ?? '')) &&
          retryable,
      };
    });
    return {
      taskId: id,
      previewId: preview.id,
      path: preview.path,
      sensitive: !!preview.sensitive,
      validation: preview.validation,
      sourceDigest: preview.source_digest,
      mode,
      targets,
    };
  }
  async retry(taskId: string, ids: string[], user: CurrentUser) {
    const { parent, preview } = await this.taskData(taskId);
    ownership(parent.created_by, user);
    const detail = await this.detail(taskId, user);
    if (
      !ids.length ||
      !ids.every((id) => detail.targets.some((t) => t.serverId === id && t.canRetry)) ||
      !preview.encrypted_source
    )
      throw new ConflictException('请选择已结束任务中的失败目标，并在参考内容保留期内重新预览');
    return this.preview(
      {
        path: preview.path,
        serverIds: ids,
        content: openSource(preview.id, preview.encrypted_source),
        sensitive: !!preview.sensitive,
        validation: preview.validation as ConfigFileValidation,
      },
      user,
    );
  }
  async restore(taskId: string, serverId: string, user: CurrentUser) {
    const { parent, changes, preview } = await this.taskData(taskId);
    ownership(parent.created_by, user);
    const original = changes.find((c) => c.server_id === serverId);
    const host = frozenHosts(preview).find((h) => h.target.id === serverId);
    if (
      !original ||
      !host ||
      original.restore_of ||
      !mayHaveApplied(original) ||
      !terminal.has(parent.status)
    )
      throw new ConflictException('请选择已结束分发任务中已写入或写入结果待核实的目标');
    if (
      original.restore_task_id &&
      (!terminal.has(original.restoreStatus ?? '') || original.restoreStatus === 'SUCCESS')
    )
      return { taskId: original.restore_task_id };
    const input = await this.taskInput([host.target], true);
    const restoreId = await this.database.db.transaction().execute(async (tx) => {
      const claimed = await tx
        .updateTable('config_file_changes')
        .set({ restore_task_id: original.id })
        .where('id', '=', original.id)
        .where('restore_task_id', original.restore_task_id ? '=' : 'is', original.restore_task_id)
        .returning('id')
        .executeTakeFirst();
      if (!claimed) {
        const other = await tx
          .selectFrom('config_file_changes')
          .select('restore_task_id')
          .where('id', '=', original.id)
          .executeTakeFirst();
        if (other?.restore_task_id) return other.restore_task_id;
        throw new ConflictException('恢复状态已变化');
      }
      const next = await this.tasks.createInTransaction(tx, input, user.id);
      await tx
        .insertInto('config_file_changes')
        .values({
          id: randomUUID(),
          task_id: next,
          preview_id: preview.id,
          server_id: serverId,
          restore_of: original.id,
          result: null,
          restore_task_id: null,
        })
        .execute();
      await tx
        .updateTable('config_file_changes')
        .set({ restore_task_id: next })
        .where('id', '=', original.id)
        .execute();
      await this.audit.record(
        user.id,
        'config-file.restore',
        'task',
        next,
        { sourceTaskId: taskId, serverId },
        tx,
      );
      return next;
    });
    return { taskId: restoreId };
  }
  private async execute(task: TaskRecord, context: TaskExecutionContext) {
    const { parent, changes, preview } = await this.taskData(task.id);
    const frozen = frozenHosts(preview),
      byServer = new Map(changes.map((c) => [c.server_id, c]));
    const content =
      !changes[0].restore_of && preview.encrypted_source
        ? openSource(preview.id, preview.encrypted_source)
        : null;
    await this.executor.execute(task, context, async (target, signal) => {
      const change = byServer.get(target.id),
        host = frozen.find((h) => h.target.id === target.id);
      if (!change || !host) throw new Error('任务目标不在已确认名单');
      const actor = await this.database.db
        .selectFrom('users')
        .select('id')
        .where('id', '=', parent.created_by)
        .where('status', '=', 'ACTIVE')
        .where('role', 'in', ['ADMIN', 'OPERATOR'])
        .executeTakeFirst();
      let result: FileWriteResult = { status: 'CONFLICT', digest: null };
      if (actor && (await sampleAllowed(this.database.db, host.target, false)) && !signal.aborted) {
        try {
          if (change.restore_of)
            result = await this.transport.restore(
              host.target,
              { path: preview.path, operationId: change.restore_of },
              signal,
            );
          else if (content !== null)
            result = await this.transport.apply(
              host.target,
              {
                path: preview.path,
                operationId: change.id,
                expected: host.reading,
                content,
                create: host.reading.state === 'MISSING',
                validation: preview.validation as ConfigFileValidation,
              },
              signal,
            );
          else result = { status: 'FAILED', digest: null };
        } catch {
          result = { status: 'UNKNOWN', digest: null };
        }
      }
      await this.record(task.id, change, result, context.leaseOwner);
      if (result.status !== 'APPLIED' && result.status !== 'RESTORED')
        throw new SshExecutionError(
          safeResultMessage[result.status],
          result.status === 'UNKNOWN' ? 'NEEDS_ATTENTION' : 'FAILED',
        );
      return { exitCode: 0 };
    });
  }
  private async record(
    taskId: string,
    change: Change,
    result: FileWriteResult,
    owner: string | undefined,
  ) {
    await this.database.db.transaction().execute(async (tx) => {
      if (owner && !(await lockTaskLease(tx, taskId, owner, true)))
        throw new TaskLeaseUnavailableError();
      await tx
        .updateTable('config_file_changes')
        .set({ result: result.status })
        .where('id', '=', change.id)
        .execute();
      await this.audit.record(
        null,
        'config-file.result',
        'task',
        taskId,
        { serverId: change.server_id, status: result.status, digest: result.digest },
        tx,
      );
    });
  }
}
