import {
  ConflictException,
  ForbiddenException,
  HttpException,
  Injectable,
  NotFoundException,
  type OnModuleInit,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import type { TransferRow } from '../../core/database/app-transfers';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { DockerResources } from '../../infrastructure/docker/resources';
import { listContainers } from '../../infrastructure/docker/containers';
import { EngineError, type DockerEngine } from '../../infrastructure/docker/engine';
import { capturePlan } from '../../infrastructure/docker/app-transfer/source';
import { captureApp } from '../../infrastructure/docker/app-transfer/capture';
import {
  cleanupOwned,
  requireCleanRestore,
  restoreApp,
  restorePlan,
} from '../../infrastructure/docker/app-transfer/restore';
import {
  hash,
  summary,
  TransferError,
  type Journal,
  type CaptureInput,
  type RestoreInput,
} from '../../infrastructure/docker/app-transfer/types';
import { ServersService } from '../servers/servers.service';
import { TasksService } from '../tasks/tasks.service';
import { TaskHandlerRegistry } from '../tasks/task-handler.registry';
import { lockTaskLease, TaskLeaseUnavailableError } from '../tasks/task-lease';
import type { TaskRecord, TaskExecutionContext } from '../tasks/tasks.types';
import { AuditService } from '../audit/audit.service';
import { AppPackages } from './transfer-store';
const ttl = 600000;
export function reason(error: unknown) {
  if (
    error instanceof HttpException ||
    error instanceof TransferError ||
    error instanceof EngineError
  )
    return error.message;
  if (error instanceof Error && 'code' in error) {
    if (error.code === 'ENOSPC') return '存储空间不足';
    if (error.code === 'ENOENT') return '备份包或校验文件已丢失';
  }
  return '文件校验、引擎连接或传输失败，请检查剩余空间、权限和连接';
}
function endpoint(t: SshTarget) {
  return hash([
    t.id,
    t.host,
    t.port,
    t.username,
    t.hostKeyFingerprint,
    t.dockerSocketPath,
    t.credentialId,
    t.credentialNonce,
  ]);
}
@Injectable()
export class AppTransfers implements OnModuleInit {
  constructor(
    private readonly db: DatabaseService,
    private readonly ssh: SshService,
    private readonly servers: ServersService,
    private readonly packages: AppPackages,
    private readonly tasks: TasksService,
    private readonly handlers: TaskHandlerRegistry,
    private readonly audit: AuditService,
  ) {}
  onModuleInit() {
    this.handlers.register({ type: 'APP_TRANSFER', execute: (t, c) => this.work(t, c) });
  }
  private async target(id: string) {
    return (await this.servers.snapshot([id], this.db.db, 'SSH'))[0];
  }
  private connect<T>(t: SshTarget, signal: AbortSignal, fn: (e: DockerEngine) => Promise<T>) {
    return this.ssh.withDocker(t, { timeout: 1800, signal }, fn);
  }
  async containers(id: string) {
    return this.connect(await this.target(id), AbortSignal.timeout(30000), async (e) =>
      (await listContainers(e)).map((c) => ({
        id: c.Id,
        name: c.Names[0]?.replace(/^\//, '') || c.Id,
        state: c.State,
        mounts: c.Mounts?.map((m) => ({
          type: m.Type,
          name: m.Name,
          destination: m.Destination,
          writable: m.RW,
        })),
      })),
    );
  }
  async make(
    server: string,
    actor: string,
    input:
      | { kind: 'BACKUP'; name: string; options: CaptureInput }
      | { kind: 'RESTORE'; packageId: string; options: RestoreInput },
    prior?: TransferRow,
  ) {
    const t = await this.target(server),
      id = randomUUID(),
      signal = AbortSignal.timeout(1800000);
    if (prior && endpoint(t) !== prior.endpoint)
      throw new ConflictException('原任务连接身份已变化');
    const preview =
      input.kind === 'BACKUP'
        ? await this.connect(t, signal, async (e) => {
            const p = await capturePlan(e, input.options, true);
            return {
              engine: p.manifest.engine,
              fingerprint: p.fingerprint,
              blocks: p.blocks,
              source: summary(p.manifest),
            };
          })
        : await this.packages.use(input.packageId, signal, (m) =>
            this.connect(t, signal, async (e) => {
              if (prior) {
                if ((await new DockerResources(e).info()).ID !== prior.engine_id)
                  throw new ConflictException('原任务引擎身份已变化');
                await requireCleanRestore(e, prior.id);
              }
              const plan = await restorePlan(e, m, input.options, id);
              if (prior && plan.engine !== prior.engine_id)
                throw new ConflictException('原任务引擎身份已变化');
              return plan;
            }),
          );
    const expires = Date.now() + ttl;
    if (!preview.blocks.length) {
      await this.db.db
        .deleteFrom('docker_app_transfers')
        .where('task_id', 'is', null)
        .where('expires_at', '<', Date.now())
        .execute();
      await this.db.db.transaction().execute(async (tx) => {
        await tx
          .insertInto('docker_app_transfers')
          .values({
            id,
            kind: input.kind,
            server_id: server,
            engine_id: preview.engine,
            endpoint: endpoint(t),
            actor_id: actor,
            package_id: input.kind === 'RESTORE' ? input.packageId : randomUUID(),
            request_json: JSON.stringify(prior ? { ...input, retryOf: prior.id } : input),
            fingerprint: preview.fingerprint,
            expires_at: expires,
            task_id: null,
          })
          .execute();
        const names =
          'source' in preview
            ? preview.source.volumes.map((v) => v.name)
            : preview.actions.filter((a) => a.kind === 'volume').map((a) => a.name);
        if (names.length)
          await tx
            .insertInto('docker_app_transfer_items')
            .values(
              names.map((name) => ({
                plan_id: id,
                kind: 'volume',
                name,
                status: 'NOT_COPIED',
                detail: '尚未处理',
                updated_at: Date.now(),
              })),
            )
            .execute();
      });
    }
    const publicPreview =
      'source' in preview
        ? preview
        : {
            actions: preview.actions,
            blocks: preview.blocks,
            warnings: preview.warnings,
            engine: preview.engine,
            platform: preview.platform,
            bindOptions: preview.bindOptions,
            volumeOptions: preview.volumeOptions,
          };
    return { ...publicPreview, id: preview.blocks.length ? null : id, expiresAt: expires };
  }
  async confirm(id: string, user: string) {
    return this.db.db.transaction().execute(async (tx) => {
      const row = await tx
        .updateTable('docker_app_transfers')
        .set((eb) => ({ fingerprint: eb.ref('fingerprint') }))
        .where('id', '=', id)
        .returningAll()
        .executeTakeFirst();
      if (!row) throw new NotFoundException('预检不存在');
      if (row.actor_id !== user) throw new ForbiddenException();
      if (row.task_id) return { taskId: row.task_id };
      if (Number(row.expires_at) <= Date.now()) throw new ConflictException('预检已过期');
      const targets = await this.servers.snapshot([row.server_id], tx, 'SSH');
      if (endpoint(targets[0]) !== row.endpoint)
        throw new ConflictException('服务器连接已变化，请重新预检');
      const taskId = await this.tasks.createInTransaction(
        tx,
        {
          type: 'APP_TRANSFER',
          name: row.kind === 'BACKUP' ? '创建应用备份包' : '跨机恢复应用',
          idempotencyKey: 'app-transfer:' + id,
          payload: {
            appTransferId: id,
            targets,
            steps: [],
            strategy: 'SEQUENTIAL',
            maxParallel: 1,
            failurePolicy: 'STOP',
            timeout: 1800,
          },
        },
        user,
      );
      await tx
        .updateTable('docker_app_transfers')
        .set({ task_id: taskId })
        .where('id', '=', id)
        .execute();
      await this.audit.record(
        user,
        'app-transfer.confirm',
        'task',
        taskId,
        { id, kind: row.kind, serverId: row.server_id },
        tx,
      );
      return { taskId };
    });
  }
  async recent(taskId?: string) {
    let query = this.db.db
      .selectFrom('docker_app_transfers as p')
      .innerJoin('tasks as t', 't.id', 'p.task_id')
      .select([
        'p.id',
        'p.server_id as serverId',
        'p.kind',
        'p.package_id as packageId',
        't.id as taskId',
        't.status',
        't.created_at as createdAt',
        't.error_summary as error',
      ])
      .orderBy('t.created_at', 'desc')
      .limit(50);
    if (taskId) query = query.where('t.id', '=', taskId);
    return query.execute();
  }
  async items(id: string) {
    return this.db.db
      .selectFrom('docker_app_transfer_items')
      .select(['kind', 'name', 'status', 'detail'])
      .where('plan_id', '=', id)
      .orderBy('updated_at')
      .execute();
  }
  private journal(id: string): Journal {
    return async (kind, name, status, detail = '') => {
      const updated_at = Date.now();
      await this.db.db
        .insertInto('docker_app_transfer_items')
        .values({ plan_id: id, kind, name, status, detail, updated_at })
        .onConflict((c) =>
          c.columns(['plan_id', 'kind', 'name']).doUpdateSet({ status, detail, updated_at }),
        )
        .execute();
    };
  }
  private async clean(row: TransferRow, log: Journal) {
    const t = await this.target(row.server_id);
    if (endpoint(t) !== row.endpoint) throw new ConflictException('源或目标连接身份已变化');
    await this.connect(t, AbortSignal.timeout(120000), async (e) => {
      if ((await new DockerResources(e).info()).ID !== row.engine_id)
        throw new ConflictException('引擎身份已变化');
      await cleanupOwned(e, row.id, log);
    });
  }
  private async failedTransfer(id: string) {
    const r = await this.db.db
      .selectFrom('docker_app_transfers as p')
      .innerJoin('tasks as t', 't.id', 'p.task_id')
      .selectAll('p')
      .select('t.status as taskStatus')
      .where('p.id', '=', id)
      .executeTakeFirst();
    if (
      !r ||
      !['FAILED', 'PARTIAL_FAILED', 'NEEDS_ATTENTION', 'CANCELLED', 'TIMED_OUT'].includes(
        r.taskStatus,
      )
    )
      throw new ConflictException('原任务须处于已终止的失败状态');
    return r;
  }
  async retryPreview(id: string, actor: string) {
    const prior = await this.failedTransfer(id);
    if (actor !== prior.actor_id) throw new ForbiddenException('只能重试自己的恢复任务');
    if (prior.kind !== 'RESTORE') throw new ConflictException('仅可重试已终止的恢复任务');
    const input = JSON.parse(prior.request_json);
    const preview = await this.make(
      prior.server_id,
      actor,
      {
        kind: 'RESTORE',
        packageId: prior.package_id,
        options: input.options,
      },
      prior,
    );
    if (preview.id)
      await this.audit.record(actor, 'app-transfer.retry-preview', 'task', prior.task_id!, {
        parent: prior.id,
        plan: preview.id,
      });
    return preview;
  }
  async recover(id: string, actor: string) {
    const r = await this.failedTransfer(id);
    await this.clean(r, this.journal(id));
    await this.audit.record(actor, 'app-transfer.cleanup', 'task', r.task_id!, { id });
    return { cleaned: true };
  }
  private async work(task: TaskRecord, ctx: TaskExecutionContext) {
    const id = task.payload.appTransferId!;
    const row = await this.db.db
      .selectFrom('docker_app_transfers')
      .selectAll()
      .where('id', '=', id)
      .where('task_id', '=', task.id)
      .executeTakeFirstOrThrow();
    const targetRun = await ctx.startTarget(row.server_id);
    const journal = this.journal(id);
    let engaged = false;
    const log: Journal = async (k, n, s, d) => {
      await journal(k, n, s, d);
      ctx.log([k, n, s, d].filter(Boolean).join(' · ') + '\n', row.server_id);
    };
    try {
      const t = await this.target(row.server_id);
      if (endpoint(t) !== row.endpoint) throw new ConflictException('服务器身份已变更');
      const signal = AbortSignal.any([ctx.signal, AbortSignal.timeout(1800000)]),
        input = JSON.parse(row.request_json);
      if (row.kind === 'BACKUP')
        await this.packages.temp(async (dir) => {
          const m = await this.connect(t, signal, async (e) => {
            engaged = true;
            return captureApp(e, input.options, id, dir, row.fingerprint, log);
          });
          await this.packages.capture(
            row.package_id,
            input.name,
            row.actor_id,
            m,
            dir,
            signal,
            async (tx) => {
              if (!ctx.leaseOwner || !(await lockTaskLease(tx, task.id, ctx.leaseOwner)))
                throw new TaskLeaseUnavailableError();
            },
          );
        });
      else
        await this.packages.use(row.package_id, signal, (m, dir) =>
          this.connect(t, signal, async (e) => {
            if (input.retryOf) await requireCleanRestore(e, input.retryOf);
            engaged = true;
            await restoreApp(e, m, input.options, id, dir, row.fingerprint, log);
          }),
        );
      await ctx.finishTarget(targetRun, 'SUCCESS', 0);
    } catch (error) {
      let msg = reason(error),
        uncertain = false;
      if (engaged) {
        try {
          await this.clean(row, journal);
        } catch {
          msg += '；候选资源需要核查，可从任务重新清理';
          uncertain = true;
        }
      }
      ctx.log(msg + '\n', row.server_id);
      await ctx.finishTarget(
        targetRun,
        uncertain ? 'NEEDS_ATTENTION' : ctx.signal.aborted ? 'CANCELLED' : 'FAILED',
        null,
        msg,
      );
    }
  }
}
