import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  OnModuleInit,
} from '@nestjs/common';
import type { Kysely } from 'kysely';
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
  ) {}
  onModuleInit() {
    this.registry.register({
      type: 'COMMAND',
      execute: (task, context) => this.executor.execute(task, context),
    });
  }
  async preview(input: CommandPreviewDto, user: CurrentUser) {
    if (!input.sourceTaskId) return this.targets.preview(input);
    const targets = await this.targets.resolve(input);
    await this.checkSource(input, user.id, user.role, targets);
    return this.targets.previewResolved(targets);
  }

  private async checkSource(
    input: CommandPreviewDto,
    userId: string,
    role: Role | undefined,
    targets: SshTarget[],
    db?: Kysely<Database>,
  ) {
    if (!input.sourceTaskId) return;
    const source = await this.tasks.row(input.sourceTaskId, db);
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
    userId: string,
    role?: Role,
  ): Promise<CreateTaskInput> {
    const scope = await this.targets.executionScope(input);
    const settings = await this.settings.get(scope?.projectId);
    if (input.sourceTaskId && !input.expectedTargetHash)
      throw new BadRequestException('请先预览所选目标');
    const targets = await this.targets.resolveForExecution(input);
    await this.checkSource(input, userId, role, targets);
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
  async execute(input: ExecuteCommandDto, userId: string, role?: Role) {
    const command = await this.prepareExecution(input, userId, role);
    const task = await this.tasks.create(
      command,
      userId,
      input.savedTargetId || input.sourceTaskId
        ? async (tx) => {
            if (input.savedTargetId) {
              await this.targets.confirmSavedSelection(tx, input, input.expectedTargetHash);
            } else {
              await lockProjectGraph(tx);
              const targets = await this.targets.resolveForExecution(input, tx);
              await this.checkSource(input, userId, role, targets, tx);
            }
          }
        : undefined,
    );
    await this.audit.record(userId, 'command.execute', 'task', task.id, {
      targetCount: command.payload.targets.length,
      ...(input.sourceTaskId && { sourceTaskId: input.sourceTaskId }),
    });
    return task;
  }
  history() {
    return this.tasks.list('COMMAND');
  }
}
