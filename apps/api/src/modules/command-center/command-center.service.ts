import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  OnModuleInit,
} from '@nestjs/common';
import type { Kysely } from 'kysely';
import { createHash } from 'node:crypto';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { lockProjectGraph } from '../projects/project-guards';
import { TasksService } from '../tasks/tasks.service';
import { ExecuteCommandDto, CommandPreviewDto } from './command.dto';
import type { CurrentUser, Role } from '../auth/auth.decorators';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import type { TaskPayload } from '../tasks/tasks.types';
import { TargetResolver } from './target-resolver.service';
import { TaskHandlerRegistry } from '../tasks/task-handler.registry';
import { MultiTargetExecutor } from '../../infrastructure/ssh/multi-target.executor';
import { AuditService } from '../audit/audit.service';
import type { CreateTaskInput } from '../tasks/tasks.types';
import { SystemSettingsService } from '../system/system-settings.service';

@Injectable()
export class CommandCenterService implements OnModuleInit {
  constructor(
    private readonly tasks: TasksService,
    private readonly targets: TargetResolver,
    private readonly registry: TaskHandlerRegistry,
    private readonly executor: MultiTargetExecutor,
    private readonly audit: AuditService,
    private readonly settings: SystemSettingsService,
    private readonly database: DatabaseService,
  ) {}
  onModuleInit() {
    this.registry.register({
      type: 'COMMAND',
      execute: (task, context) => this.executor.execute(task, context),
    });
  }
  async preview(input: CommandPreviewDto, user: CurrentUser) {
    if (!input.sourceTaskId) return this.targets.preview(input);
    const source = await this.sourceTask(input, input.sourceTaskId, user.id, user.role);
    const targets = await this.targets.resolve(input);
    await this.checkSourceTargets(source, targets);
    return this.targets.previewResolved(targets);
  }

  private async sourceTask(
    input: CommandPreviewDto,
    sourceId: string,
    userId: string,
    role: Role | undefined,
    db?: Kysely<Database>,
  ) {
    const source = await this.tasks.row(sourceId, db);
    if (role !== 'ADMIN' && (role !== 'OPERATOR' || source.created_by !== userId))
      throw new ForbiddenException('只能从自己提交的任务选择目标');
    if (
      !['COMMAND', 'OPERATION_PLAN'].includes(source.task_type) ||
      input.savedTargetId ||
      input.groupIds?.length ||
      input.tags?.length ||
      input.deploymentTargetIds?.length ||
      input.projectIds?.length ||
      input.environmentIds?.length ||
      !input.serverIds?.length
    )
      throw new BadRequestException('请选择原命令或运维方案中的具体服务器');
    return source;
  }

  private async checkSourceTargets(
    source: { id: string; payload_json: string },
    targets: SshTarget[],
    db?: Kysely<Database>,
  ) {
    const snapshots = new Map(
      (JSON.parse(source.payload_json) as TaskPayload).targets.map((t) => [t.id, t]),
    );
    const rows = await this.tasks.targets(source.id, undefined, db);
    const eligible = new Set(
      rows
        .filter((r) => ['FAILED', 'NEEDS_ATTENTION', 'TIMED_OUT', 'CANCELLED'].includes(r.status))
        .map((r) => r.serverId),
    );
    for (const t of targets) {
      const old = snapshots.get(t.id);
      if (!old || !eligible.has(t.id))
        throw new BadRequestException('所选服务器不在原任务的异常目标中');
      if (
        !old.credentialNonce ||
        old.host !== t.host ||
        old.port !== t.port ||
        old.username !== t.username ||
        old.credentialId !== t.credentialId ||
        old.credentialNonce !== t.credentialNonce ||
        old.hostKeyFingerprint !== t.hostKeyFingerprint
      )
        throw new ConflictException(
          t.name + ' 的 SSH 配置与原任务不一致，请先核对服务器，再从运维命令重新选择',
        );
    }
  }

  private async prepareExecution(
    input: ExecuteCommandDto,
    db?: Kysely<Database>,
  ): Promise<CreateTaskInput> {
    const scope = await this.targets.executionScope(input);
    const settings = await this.settings.get(scope?.projectId, db);
    const targets = await this.targets.resolveForExecution(input, db);
    return {
      type: 'COMMAND',
      name: input.name ?? '临时命令',
      scope,
      payload: {
        ...(input.interactive && { interactive: true }),
        targets,
        ...(input.sourceTaskId && { sourceTaskId: input.sourceTaskId }),
        steps: [{ name: '执行命令', command: input.command }],
        strategy: input.strategy,
        maxParallel: input.maxParallel ?? settings.defaultMaxParallelTargets,
        failurePolicy: input.failurePolicy ?? settings.defaultOperationFailurePolicy,
        timeout: input.timeout ?? settings.defaultOperationTimeoutSeconds,
        commandSelection: {
          targets: {
            savedTargetId: input.savedTargetId,
            serverIds: input.serverIds,
            groupIds: input.groupIds,
            deploymentTargetIds: input.deploymentTargetIds,
            tags: input.tags,
            projectIds: input.projectIds,
            environmentIds: input.environmentIds,
          },
          confirmedTargetHash: input.expectedTargetHash,
        },
      },
    };
  }

  private async executeConfirmed(
    input: ExecuteCommandDto,
    sourceId: string | undefined,
    userId: string,
    role?: Role,
  ) {
    if (!input.expectedTargetHash) throw new BadRequestException('请先预览所选目标');
    const id = await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      const source = sourceId
        ? await this.sourceTask(input, sourceId, userId, role, tx)
        : undefined;
      const key =
        input.confirmationId &&
        `${source ? 'source-command' : 'command-confirm'}:${userId}:${input.confirmationId}`;
      // Bind the submitted choices, including omitted defaults. A retry may arrive after settings or hosts change.
      const hash =
        key &&
        createHash('sha256')
          .update(
            JSON.stringify([
              source?.id,
              input.serverIds,
              input.expectedTargetHash,
              input.command,
              input.name,
              input.strategy,
              input.maxParallel,
              input.failurePolicy,
              input.timeout,
              input.interactive,
              ...(!source
                ? [
                    input.groupIds,
                    input.tags,
                    input.savedTargetId,
                    input.projectIds,
                    input.environmentIds,
                    input.deploymentTargetIds,
                  ]
                : []),
            ]),
          )
          .digest('hex');
      if (key) {
        const prior = await tx
          .selectFrom('tasks')
          .select(['id', 'payload_json', 'deleted_at'])
          .where('idempotency_key', '=', key)
          .executeTakeFirst();
        if (prior) {
          if (prior.deleted_at !== null) throw new ConflictException('本次确认创建的任务已删除');
          if (
            (JSON.parse(prior.payload_json) as TaskPayload).commandSelection?.confirmationHash !==
            hash
          )
            throw new ConflictException('本次确认已用于其他命令或目标，请重新预览');
          return prior.id;
        }
      }
      const command = await this.prepareExecution(input, tx);
      if (source) await this.checkSourceTargets(source, command.payload.targets, tx);
      if (input.savedTargetId)
        await this.targets.confirmSavedSelection(tx, input, input.expectedTargetHash);
      if (key && hash) {
        command.idempotencyKey = key;
        command.payload.commandSelection!.confirmationHash = hash;
      }
      const taskId = await this.tasks.createInTransaction(tx, command, userId);
      await this.audit.record(
        userId,
        'command.execute',
        'task',
        taskId,
        {
          targetCount: command.payload.targets.length,
          ...(source && { sourceTaskId: source.id }),
        },
        tx,
      );
      return taskId;
    });
    return this.tasks.get(id);
  }

  async execute(input: ExecuteCommandDto, userId: string, role?: Role) {
    if (input.sourceTaskId || input.confirmationId)
      return this.executeConfirmed(input, input.sourceTaskId, userId, role);
    const command = await this.prepareExecution(input);
    const task = await this.tasks.create(
      command,
      userId,
      input.savedTargetId
        ? (tx) => this.targets.confirmSavedSelection(tx, input, input.expectedTargetHash)
        : undefined,
    );
    await this.audit.record(userId, 'command.execute', 'task', task.id, {
      targetCount: command.payload.targets.length,
    });
    return task;
  }
  history() {
    return this.tasks.list('COMMAND');
  }
}
