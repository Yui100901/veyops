import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  Logger,
  Optional,
  NotFoundException,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { setTimeout as delay } from 'node:timers/promises';
import { activeFlowStatuses, graphTaskKeyPrefix } from '../execution-graphs/graph-run-lifecycle';
import { TaskHandlerRegistry } from './task-handler.registry';
import { Kysely, Selectable, sql, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import { Database, TaskTargetsTable, TasksTable } from '../../core/database/schema';
import {
  CreateTaskInput,
  TaskExecutionContext,
  TaskPayload,
  failedTaskStatuses,
  terminalTaskStatuses,
  effectiveTargetFailurePolicy,
} from './tasks.types';
import { TaskLogService, redactTaskLog } from './task-log.service';
import { lockTaskLease, TaskLeaseUnavailableError } from './task-lease';
import type { CurrentUser } from '../auth/auth.decorators';
import { AuditService } from '../audit/audit.service';
import { pendingReleaseApprovalTime, serviceReleasePolicy } from '../deployments/release-policy';
import { deploymentScopeKey } from '../deployments/deployment-scope';
import { lockAvailableArtifacts } from '../artifacts/artifact-availability';
import {
  graphUnscopedArtifactService,
  storeDeliveryProfile,
} from '../pipelines/delivery-execution-profile';
import { isStandaloneGraphBuild } from '../pipelines/pipeline.types';
import { lockProjectGraph } from '../projects/project-guards';
import { taskPayloadResourceReferences } from '../projects/project-resource-references';
import { unavailableReference } from '../projects/project-resource-protection';
import { encodeTaskCenterCursor, taskCenterCursor, type TaskCenterQuery } from './task-center.dto';
import {
  canAdmitServerWork,
  inheritsServerSlot,
  isQueuedOperation,
  nextServerWorkOrder,
} from './server-execution-queue';
import { defaultServerConcurrency, SystemSettingsService } from '../system/system-settings.service';
import { imageOperationSummary, imageTaskName } from '../images/image-operation.types';

const terminal = new Set<string>(terminalTaskStatuses);
export const isTerminalStatus = (status: string) => terminal.has(status);
function retryable(task: Selectable<TasksTable>, target: Selectable<TaskTargetsTable>) {
  if (task.idempotency_key?.startsWith('ai-repair:')) return false;
  return (
    (task.task_type === 'COMMAND' || task.task_type === 'OPERATION_PLAN') &&
    isTerminalStatus(task.status) &&
    task.status !== 'NEEDS_ATTENTION' &&
    Boolean(target.server_id) &&
    ((target.status === 'FAILED' && target.exit_code !== null) ||
      (target.status === 'CANCELLED' && target.started_at === null))
  );
}

export function taskDto(task: Selectable<TasksTable>) {
  return presentTask(task, JSON.parse(task.payload_json) as TaskPayload);
}

function presentTask(task: Selectable<TasksTable>, payload: TaskPayload) {
  const pipeline = task.task_type === 'PIPELINE' ? payload.pipeline : undefined;
  const flowRunId =
    payload.simplifiedAction?.runId ?? pipeline?.graphGate?.runId ?? payload.pipeline?.graph?.runId;
  const flowNodeId = payload.simplifiedAction?.nodeId ?? pipeline?.graphGate?.nodeId;
  const result = task.result_json ? JSON.parse(task.result_json) : null;
  return {
    id: task.id,
    ...(payload.sourceTaskId && { sourceTaskId: payload.sourceTaskId }),
    type: task.task_type,
    name: payload.imageOperation ? imageTaskName(payload.imageOperation) : task.name,
    status: task.status,
    createdBy: task.created_by,
    projectId: task.project_id,
    serviceId: task.service_id,
    environmentId: task.environment_id,
    createdAt: task.created_at,
    startedAt: task.started_at,
    finishedAt: task.finished_at,
    errorSummary: task.error_summary,
    result,
    operationPlanVersionId: task.operation_plan_version_id,
    ...(payload.interactive && { interactive: true as const }),
    commandTemplate: payload.commandTemplate ?? null,
    ...(payload.imageRebuild && {
      pipelineRunId: payload.imageRebuild.runId,
      executionMode: 'BUILD_ONLY',
      deliveryStage: 'BUILD',
    }),
    ...(payload.imageOperation && {
      imageOperation: imageOperationSummary(task.id, payload.imageOperation),
    }),
    retryOf: payload.retryOf ?? null,
    ...(task.project_id && flowRunId && { flowRunId, flowNodeId }),
    ...(task.task_type === 'PIPELINE'
      ? {
          executionMode: pipeline?.deployAfterBuild ? 'DEPLOY' : (pipeline?.mode ?? 'DEPLOY'),
          deliveryStage: pipeline?.mode === 'BUILD_ONLY' ? 'BUILD' : 'DEPLOY',
          deployAfterBuild: pipeline?.deployAfterBuild ?? false,
          sourceBuildTaskId: pipeline?.sourceBuildTaskId ?? null,
          deploymentTaskId: (result?.deploymentTaskId as string | undefined) ?? null,
          deploymentSkippedReason: (result?.deploymentSkippedReason as string | undefined) ?? null,
          pipelineRunId: pipeline?.runId ?? null,
          triggerType: pipeline?.triggerType ?? 'MANUAL',
          approvalStatus: task.release_approved_by
            ? 'APPROVED'
            : task.status === 'PENDING' && task.available_at === pendingReleaseApprovalTime
              ? 'PENDING'
              : null,
        }
      : {}),
  };
}

@Injectable()
export class TasksService {
  private readonly logger = new Logger(TasksService.name);
  private readonly cancellations = new Map<string, AbortController>();
  constructor(
    private readonly database: DatabaseService,
    private readonly logStore: TaskLogService,
    @Optional() private readonly registry?: TaskHandlerRegistry,
    @Optional() private readonly settings?: SystemSettingsService,
    @Optional() private readonly audit?: AuditService,
  ) {}
  bindCancellation(id: string, controller: AbortController): () => void {
    this.cancellations.set(id, controller);
    return () => {
      if (this.cancellations.get(id) === controller) this.cancellations.delete(id);
    };
  }
  async create(
    input: CreateTaskInput,
    userId: string,
    beforeInsert?: (tx: Transaction<Database>) => Promise<string | void>,
    afterInsert?: (tx: Transaction<Database>, taskId: string) => Promise<void>,
  ) {
    const taskId = await this.database.db.transaction().execute(async (tx) => {
      if (input.scope?.projectId) await lockProjectGraph(tx);
      const existing = await beforeInsert?.(tx);
      if (!existing && input.scope?.projectId) {
        const references = taskPayloadResourceReferences(
          {
            sourceKind: 'TASK',
            sourceId: input.scope.projectId,
            state: 'PENDING',
            serviceId: input.scope.serviceId,
            environmentId: input.scope.environmentId,
          },
          input.payload,
        );
        const scoped = [
          ...references,
          ...(input.scope.serviceId
            ? [{ resourceType: 'SERVICE' as const, resourceId: input.scope.serviceId }]
            : []),
          ...(input.scope.environmentId
            ? [{ resourceType: 'ENVIRONMENT' as const, resourceId: input.scope.environmentId }]
            : []),
          ...(input.scope.targetId
            ? [{ resourceType: 'LEGACY_TARGET' as const, resourceId: input.scope.targetId }]
            : []),
        ];
        const pipeline = input.payload.pipeline;
        const internalService =
          pipeline?.graph && pipeline.mode === 'BUILD_ONLY'
            ? graphUnscopedArtifactService(input.scope.projectId).id
            : undefined;
        const artifactRootRunId =
          pipeline?.mode === 'DEPLOY_ARTIFACT' &&
          input.idempotencyKey?.startsWith(graphTaskKeyPrefix)
            ? pipeline.artifactRootRunId
            : undefined;
        const projectResources = scoped.filter(
          ({ resourceId, resourceType }) =>
            resourceType !== 'SERVICE' || resourceId !== internalService,
        );
        if (
          await unavailableReference(tx, input.scope.projectId, projectResources, {
            artifactRootRunId,
          })
        )
          throw new ConflictException('任务引用的资源已变化，请重新预览');
      }
      const id = existing || (await this.createInTransaction(tx, input, userId));
      await afterInsert?.(tx, id);
      return id;
    });
    return this.get(taskId);
  }
  async createInTransaction(tx: Transaction<Database>, input: CreateTaskInput, userId: string) {
    const targets = input.payload.targets;
    if (
      (!targets.length &&
        input.type !== 'GRAPH_MODULE' &&
        input.type !== 'IMAGE_REBUILD' &&
        !isStandaloneGraphBuild(input.payload.pipeline)) ||
      new Set(targets.map((target) => target.id)).size !== targets.length
    )
      throw new BadRequestException('任务目标必须明确指定且不能重复');
    const id = randomUUID();
    const now = Date.now();
    if (input.registrationProfile)
      await storeDeliveryProfile(tx, input.registrationProfile, userId);
    const pipeline = input.payload.pipeline;
    if (pipeline?.deploymentArtifacts?.length)
      await lockAvailableArtifacts(
        tx,
        pipeline.deploymentArtifacts.map((artifact) => artifact.id),
      );
    let payload = input.payload;
    const policy = effectiveTargetFailurePolicy(
      input.type,
      payload.strategy,
      payload.failurePolicy,
    );
    if (policy !== payload.failurePolicy) payload = { ...payload, failurePolicy: policy };
    if (pipeline && targets.some((target) => target.credentialId && !target.credentialNonce)) {
      const ids = [
        ...new Set(targets.flatMap((target) => (target.credentialId ? [target.credentialId] : []))),
      ];
      const credentials = await tx
        .selectFrom('credentials')
        .select(['id', 'nonce'])
        .where('id', 'in', ids)
        .where('status', '=', 'ACTIVE')
        .execute();
      const versions = new Map(credentials.map((credential) => [credential.id, credential.nonce]));
      payload = {
        ...payload,
        targets: targets.map((target) => ({
          ...target,
          credentialNonce: target.credentialNonce ?? versions.get(target.credentialId ?? ''),
        })),
      };
    }
    let availableAt = now;
    if (input.type === 'PIPELINE' && pipeline && pipeline.mode !== 'BUILD_ONLY') {
      const { policy } = await serviceReleasePolicy(tx, pipeline.serviceId, pipeline.environmentId);
      const requireApproval =
        policy.requireApproval || Boolean(pipeline.releasePolicy?.requireApproval);
      const requireCodeReview = Boolean(
        policy.requireCodeReview || pipeline.releasePolicy?.requireCodeReview,
      );
      const releasePolicy = pipeline.rollbackOfDeploymentId
        ? {
            ...(pipeline.releasePolicy ?? policy),
            requireApproval,
            requireCodeReview,
            rollbackMode: 'OFF' as const,
          }
        : { ...policy, requireApproval, requireCodeReview };
      payload = { ...payload, pipeline: { ...pipeline, releasePolicy } };
      if (requireApproval) availableAt = pendingReleaseApprovalTime;
    }
    const inserted = await tx
      .insertInto('tasks')
      .values({
        id,
        task_type: input.type,
        name: input.name,
        created_by: userId,
        operation_plan_version_id: input.operationPlanVersionId ?? null,
        project_id: input.scope?.projectId ?? null,
        service_id: input.scope?.serviceId ?? null,
        environment_id: input.scope?.environmentId ?? null,
        target_id: input.scope?.targetId ?? null,
        idempotency_key: input.idempotencyKey ?? null,
        payload_json: JSON.stringify(payload),
        created_at: now,
        updated_at: now,
        available_at: availableAt,
        log_file_key: this.logStore.key(id, now),
      })
      .onConflict((conflict) => conflict.column('idempotency_key').doNothing())
      .returning('id')
      .executeTakeFirst();
    if (!inserted) {
      const existing = await tx
        .selectFrom('tasks')
        .select('id')
        .where('idempotency_key', '=', input.idempotencyKey!)
        .executeTakeFirstOrThrow();
      return existing.id;
    }
    if (targets.length) {
      const order = new Map<string, number>();
      if (isQueuedOperation(input.type)) {
        for (const serverId of targets.map(({ id }) => id).sort())
          order.set(serverId, await nextServerWorkOrder(tx, serverId));
      }
      await tx
        .insertInto('task_targets')
        .values(
          targets.map((target) => ({
            id: randomUUID(),
            task_id: id,
            server_id: target.id,
            execution_queued_at: order.get(target.id) ?? null,
            server_name_snapshot: target.name,
            release_scope_key:
              input.type === 'PIPELINE' &&
              pipeline?.mode === 'DEPLOY_ARTIFACT' &&
              (pipeline.graphDeployment || pipeline.rollbackOfDeploymentId)
                ? deploymentScopeKey(pipeline, target.id)
                : null,
            host_snapshot: target.host,
            port_snapshot: target.port,
            username_snapshot: target.username,
            credential_id_snapshot: target.credentialId,
            fingerprint_snapshot: target.hostKeyFingerprint,
          })),
        )
        .execute();
    }
    // Graph artifact producers keep their authored task scope while recording
    // delivery history against the backing service and environment.
    const deliveryServiceId = input.registrationProfile?.serviceId ?? input.scope?.serviceId;
    const deliveryEnvironmentId = input.registrationProfile
      ? pipeline?.environmentId
      : input.scope?.environmentId;
    if (input.pipelineRun && input.scope?.projectId && deliveryServiceId && deliveryEnvironmentId) {
      const run = input.pipelineRun;
      await tx
        .insertInto('pipeline_runs')
        .values({
          id: run.id,
          task_id: id,
          pipeline_id: run.pipelineId,
          pipeline_version_id: run.pipelineVersionId,
          project_id: input.scope.projectId,
          service_id: deliveryServiceId,
          environment_id: deliveryEnvironmentId,
          target_id: input.scope.targetId ?? null,
          target_selection_json: payload.pipeline?.targetSelection
            ? JSON.stringify(payload.pipeline.targetSelection)
            : null,
          git_ref: run.gitRef,
          commit_sha: run.commitSha,
          build_location_snapshot: run.buildLocation,
          artifact_type_snapshot: run.artifactType,
          trigger_type: run.triggerType ?? 'MANUAL',
          created_at: now,
        })
        .execute();
    }
    return id;
  }
  async list(type?: string) {
    let query = this.database.db.selectFrom('tasks').selectAll().where('deleted_at', 'is', null);
    if (type) query = query.where('task_type', '=', type);
    return (await query.orderBy('created_at', 'desc').limit(100).execute()).map(taskDto);
  }
  async center({ status, q, before, limit = 100 }: TaskCenterQuery) {
    const db = this.database.db;
    const tasks = db
      .selectFrom('tasks as task')
      .select([
        'task.id',
        'task.name',
        'task.status',
        'task.created_at as createdAt',
        'task.created_by as createdBy',
        'task.project_id as projectId',
        sql<string | null>`null`.as('projectName'),
        'task.started_at as startedAt',
        'task.finished_at as finishedAt',
        sql<string | null>`null`.as('flowId'),
        sql<number | null>`null`.as('version'),
        sql<0 | 1>`0`.as('kind'),
        sql<string | null>`null`.as('batchId'),
      ])
      .where('task.deleted_at', 'is', null)
      .where(
        'task.id',
        'not in',
        db
          .selectFrom('execution_node_runs')
          .select('task_id')
          .where('task_id', 'is not', null)
          .unionAll(
            db.selectFrom('execution_flow_runs').select('task_id').where('task_id', 'is not', null),
          ),
      )
      // A completed snapshot can be replaced by the action task on the same node.
      .where(({ not, exists, selectFrom, ref }) =>
        not(
          exists(
            selectFrom('execution_node_runs as dispatch')
              .innerJoin('execution_flow_runs as owner', 'owner.id', 'dispatch.run_id')
              .select('dispatch.id')
              .whereRef('owner.project_id', '=', 'task.project_id')
              .where('task.task_type', '=', 'GRAPH_MODULE')
              .where('task.idempotency_key', 'like', graphTaskKeyPrefix + '%:snapshot')
              .where(
                'dispatch.id',
                '=',
                sql<string>`replace(
                  substr(${ref('task.idempotency_key')}, ${graphTaskKeyPrefix.length + 1}),
                  ${':snapshot'}, ''
                )`,
              ),
          ),
        ),
      );
    const runs = db
      .selectFrom('execution_flow_runs as run')
      .leftJoin('release_batch_members as batch', 'batch.run_id', 'run.id')
      .innerJoin('projects as project', 'project.id', 'run.project_id')
      .select((eb) => [
        'run.id',
        'run.flow_name as name',
        'run.status',
        'run.created_at as createdAt',
        'run.created_by as createdBy',
        'run.project_id as projectId',
        'project.name as projectName',
        eb
          .selectFrom('execution_node_runs as node')
          .select((node) => node.fn.min<number>('node.started_at').as('firstStartedAt'))
          .whereRef('node.run_id', '=', 'run.id')
          .as('startedAt'),
        'run.finished_at as finishedAt',
        'run.flow_id as flowId',
        'run.version',
        sql<1>`1`.as('kind'),
        'batch.batch_id as batchId',
      ])
      .where('run.deleted_at', 'is', null)
      .where('run.parent_run_id', 'is', null);
    let entries = db.selectFrom(tasks.unionAll(runs).as('entry')).selectAll();
    if (status === 'ACTIVE')
      entries = entries.where('entry.status', 'in', ['PENDING', ...activeFlowStatuses]);
    else if (status === 'FAILED') entries = entries.where('entry.status', 'in', failedTaskStatuses);
    else if (status === 'SUCCESS') entries = entries.where('entry.status', '=', 'SUCCESS');
    const term = q?.trim().replace(/[!%_]/g, '!$&');
    if (term)
      entries = entries.where(
        ({ ref }) =>
          sql<boolean>`lower(${ref('entry.name')}) like lower(${'%' + term + '%'}) escape '!'`,
      );
    if (before) {
      const cursor = taskCenterCursor(before);
      entries = entries.where(({ eb, or, and }) =>
        or([
          eb('entry.createdAt', '<', cursor.createdAt),
          and([eb('entry.createdAt', '=', cursor.createdAt), eb('entry.id', '<', cursor.id)]),
          and([
            eb('entry.createdAt', '=', cursor.createdAt),
            eb('entry.id', '=', cursor.id),
            eb('entry.kind', '<', cursor.kind),
          ]),
        ]),
      );
    }
    const rows = await entries
      .orderBy('entry.createdAt', 'desc')
      .orderBy('entry.id', 'desc')
      .orderBy('entry.kind', 'desc')
      .limit(limit + 1)
      .execute();
    const page = rows.slice(0, limit);
    const taskIds = page.filter(({ kind }) => kind === 0).map(({ id }) => id);
    const details = taskIds.length
      ? await db
          .selectFrom('tasks')
          .selectAll()
          .where('id', 'in', taskIds)
          .where('deleted_at', 'is', null)
          .execute()
      : [];
    const byId = new Map(details.map((task) => [task.id, taskDto(task)]));
    const items = page
      .map(({ kind, batchId, ...row }) =>
        kind === 1
          ? {
              ...row,
              type: 'EXECUTION_FLOW' as const,
              flowRunId: row.id,
              result: null,
              ...(batchId && { batchId }),
            }
          : byId.get(row.id),
      )
      .filter((item) => item !== undefined);
    return {
      items,
      nextBefore: rows.length > limit ? encodeTaskCenterCursor(page.at(-1)!) : null,
    };
  }
  async row(id: string, db: Kysely<Database> = this.database.db) {
    const task = await db
      .selectFrom('tasks')
      .selectAll()
      .where('id', '=', id)
      .where('deleted_at', 'is', null)
      .executeTakeFirst();
    if (!task) throw new NotFoundException('任务不存在');
    return task;
  }
  async get(id: string) {
    const task = await this.row(id);
    const payload = JSON.parse(task.payload_json) as TaskPayload;
    const definition = task.task_type === 'PIPELINE' ? payload.pipeline?.definition : undefined;
    const dto = presentTask(task, payload);
    const linkedNode =
      !dto.flowRunId &&
      task.project_id &&
      task.task_type === 'GRAPH_MODULE' &&
      task.idempotency_key?.startsWith(graphTaskKeyPrefix)
        ? await this.database.db
            .selectFrom('execution_node_runs as node')
            .innerJoin('execution_flow_runs as run', 'run.id', 'node.run_id')
            .select(['node.run_id as flowRunId', 'node.node_id as flowNodeId'])
            .where('node.id', '=', task.idempotency_key.slice(graphTaskKeyPrefix.length))
            .where('node.task_id', '=', task.id)
            .where('run.project_id', '=', task.project_id)
            .executeTakeFirst()
        : undefined;
    return {
      ...dto,
      ...linkedNode,
      ...(isTerminalStatus(task.status) &&
        !task.lease_owner &&
        !(await this.ownedByFlow(task)) && {
          canDelete: true as const,
        }),
      ...(this.reusableCommand(task.task_type, payload) && { canReuseCommand: true as const }),
      ...(definition?.nodes?.length && {
        pipelineGraph: {
          buildLocation: definition.buildLocation,
          nodes: definition.nodes.map(({ id, type, name }) => ({ id, type, name })),
        },
      }),
    };
  }

  private reusableCommand(type: string, payload: TaskPayload) {
    const command = payload.steps?.[0]?.command;
    return type === 'COMMAND' &&
      payload.steps?.length === 1 &&
      command &&
      !payload.commandTemplate &&
      !payload.interactive &&
      !payload.graphModule &&
      !payload.aiRepair &&
      !payload.environment &&
      redactTaskLog(command) === command
      ? command
      : undefined;
  }

  async commandReuse(id: string, user: CurrentUser) {
    const task = await this.row(id);
    if (user.role !== 'ADMIN' && task.created_by !== user.id)
      throw new ForbiddenException('仅执行者和管理员可以沿用该命令');
    const payload = JSON.parse(task.payload_json) as TaskPayload;
    const command = this.reusableCommand(task.task_type, payload);
    if (!command) throw new BadRequestException('该任务没有可沿用的临时命令');
    return {
      name: task.name,
      command,
      timeout: payload.timeout,
      strategy: payload.strategy,
      maxParallel: payload.maxParallel,
      failurePolicy: payload.failurePolicy,
      selection: payload.commandSelection?.targets ?? {
        serverIds: payload.targets.map(({ id }) => id),
      },
      previousTargetHash: payload.commandSelection?.confirmedTargetHash,
      previousTargets: payload.targets.map(({ id, name, host }) => ({ id, name, host })),
    };
  }
  async targets(id: string, user?: CurrentUser, db: Kysely<Database> = this.database.db) {
    const task = await this.row(id, db);
    const snapshot = JSON.parse(task.payload_json) as TaskPayload;
    const versionedTargets = new Set(
      snapshot.targets?.filter((target) => target.credentialNonce).map((target) => target.id),
    );
    const rows = await db
      .selectFrom('task_targets')
      .selectAll()
      .where('task_id', '=', id)
      .orderBy('server_name_snapshot')
      .execute();
    return rows.map((row) => ({
      id: row.id,
      serverId: row.server_id,
      serverName: row.server_name_snapshot,
      host: row.host_snapshot,
      status: row.status,
      exitCode: row.exit_code,
      startedAt: row.started_at,
      finishedAt: row.finished_at,
      errorSummary: row.error_summary,
      sshFailure: row.result_json && JSON.parse(row.result_json)?.sshFailure,
      canRetry:
        !!user &&
        (user.role === 'ADMIN' || (user.role === 'OPERATOR' && task.created_by === user.id)) &&
        !snapshot.interactive &&
        retryable(task, row) &&
        versionedTargets.has(row.server_id!),
    }));
  }
  async retryTarget(id: string, targetId: string, user: CurrentUser) {
    const task = await this.row(id);
    if (user.role !== 'ADMIN' && (user.role !== 'OPERATOR' || task.created_by !== user.id))
      throw new ForbiddenException('只能重试本人提交的任务');
    const target = await this.database.db
      .selectFrom('task_targets')
      .selectAll()
      .where('task_id', '=', id)
      .where('id', '=', targetId)
      .executeTakeFirst();
    if (!target) throw new NotFoundException('任务目标不存在');
    if (!retryable(task, target)) throw new ConflictException('此目标的执行结果不允许重试');
    const payload = JSON.parse(task.payload_json) as TaskPayload;
    if (payload.interactive) throw new ConflictException('请重新发起交互任务');
    const previous = payload.targets.find((item) => item.id === target.server_id);
    if (!previous?.credentialNonce)
      throw new ConflictException('原任务缺少可核对的 SSH 快照，请重新提交');
    return this.create(
      {
        type: task.task_type === 'OPERATION_PLAN' ? 'OPERATION_PLAN' : 'COMMAND',
        name: task.name.startsWith('重试 · ') ? task.name : `重试 · ${task.name}`,
        operationPlanVersionId: task.operation_plan_version_id ?? undefined,
        idempotencyKey: `retry:${targetId}`,
        scope: {
          projectId: task.project_id ?? undefined,
          serviceId: task.service_id ?? undefined,
          environmentId: task.environment_id ?? undefined,
          targetId: task.target_id ?? undefined,
        },
        payload: {
          ...payload,
          targets: [previous],
          strategy: 'SEQUENTIAL',
          maxParallel: 1,
          retryOf: { taskId: id, targetId },
        },
      },
      user.id,
      async (tx) => {
        const current = await tx
          .selectFrom('servers as s')
          .innerJoin('credentials as c', 'c.id', 's.credential_id')
          .select([
            's.host',
            's.port',
            's.username',
            's.credential_id',
            's.host_key_fingerprint',
            'c.nonce',
          ])
          .where('s.id', '=', previous.id)
          .where('s.is_active', '=', 1)
          .where('c.status', '=', 'ACTIVE')
          .where('c.type', 'in', ['SSH_PASSWORD', 'SSH_KEY'])
          .executeTakeFirst();
        if (
          !current ||
          current.host !== previous.host ||
          current.port !== previous.port ||
          current.username !== previous.username ||
          current.credential_id !== previous.credentialId ||
          current.host_key_fingerprint !== previous.hostKeyFingerprint ||
          current.nonce !== previous.credentialNonce
        )
          throw new ConflictException('服务器或 SSH 凭据已变化，请重新选择目标提交任务');
        if (
          task.project_id &&
          !(await tx
            .selectFrom('projects')
            .select('id')
            .where('id', '=', task.project_id)
            .where('deleted_at', 'is', null)
            .executeTakeFirst())
        )
          throw new ConflictException('任务关联的项目已删除');
      },
    );
  }
  async steps(id: string) {
    await this.row(id);
    return (
      await this.database.db
        .selectFrom('task_steps')
        .selectAll()
        .where('task_id', '=', id)
        .orderBy('step_order')
        .execute()
    ).map((row) => ({
      id: row.id,
      targetId: row.task_target_id,
      serverId: row.execution_target_key,
      key: row.step_key,
      name: (JSON.parse(row.input_json) as { name?: string }).name ?? row.step_key,
      order: row.step_order,
      status: row.status,
      exitCode: row.exit_code,
      startedAt: row.started_at,
      finishedAt: row.finished_at,
    }));
  }
  async logs(id: string, offset = 0) {
    const task = await this.row(id);
    return this.logStore.read(task.log_file_key, offset, terminal.has(task.status));
  }
  async targetLogs(id: string, targetId: string, offset = 0) {
    const task = await this.row(id);
    const target = await this.database.db
      .selectFrom('task_targets')
      .select('server_id')
      .where('task_id', '=', id)
      .where('id', '=', targetId)
      .executeTakeFirst();
    if (!target) throw new NotFoundException('任务目标不存在');
    return this.logStore.readTarget(
      task.log_file_key,
      target.server_id,
      offset,
      terminal.has(task.status),
    );
  }
  async recentLog(id: string) {
    return this.logStore.tail((await this.row(id)).log_file_key);
  }

  private async ownedByFlow(
    task: Pick<Selectable<TasksTable>, 'id' | 'idempotency_key'>,
    db: Kysely<Database> = this.database.db,
  ) {
    if (task.idempotency_key?.startsWith(graphTaskKeyPrefix)) return true;
    const linked = await db
      .selectFrom('execution_flow_runs')
      .select('task_id')
      .where('task_id', '=', task.id)
      .unionAll(
        db.selectFrom('execution_node_runs').select('task_id').where('task_id', '=', task.id),
      )
      .executeTakeFirst();
    return Boolean(linked);
  }

  async remove(id: string, user: CurrentUser) {
    await this.database.db.transaction().execute(async (tx) => {
      const task = await tx
        .selectFrom('tasks')
        .select(['id', 'created_by', 'status', 'lease_owner', 'idempotency_key'])
        .where('id', '=', id)
        .where('deleted_at', 'is', null)
        .executeTakeFirst();
      if (!task) throw new NotFoundException('任务不存在');
      if (user.role !== 'ADMIN' && task.created_by !== user.id)
        throw new ForbiddenException('仅执行者和管理员可以删除任务');
      if (await this.ownedByFlow(task, tx))
        throw new ConflictException('请在所属执行流中删除该运行记录');
      if (!isTerminalStatus(task.status) || task.lease_owner)
        throw new ConflictException('任务结束后才可以删除');
      const now = Date.now();
      const updated = await tx
        .updateTable('tasks')
        .set({ deleted_at: now, updated_at: now })
        .where('id', '=', id)
        .where('deleted_at', 'is', null)
        .where('status', 'in', terminalTaskStatuses)
        .where('lease_owner', 'is', null)
        .returning('id')
        .executeTakeFirst();
      if (!updated) throw new ConflictException('任务状态已变化，请刷新后重试');
      await this.audit?.record(user.id, 'task.delete', 'task', id, {}, tx);
    });
    await this.cleanupDeletedLogs([id]);
    return { id };
  }

  async cleanupDeletedLogs(taskIds: readonly string[]) {
    try {
      const { failed } = await this.logStore.cleanupDeleted(this.database.db, taskIds);
      if (failed) this.logger.warn(`有 ${failed} 份已删除任务的日志等待清理`);
    } catch {
      this.logger.warn('已删除任务的日志等待后台清理');
    }
  }

  async cancel(id: string, reconcileGraph = true) {
    const row = await this.row(id);
    if (isTerminalStatus(row.status)) throw new BadRequestException('已结束的任务不能取消');
    const now = Date.now();
    await this.database.db.transaction().execute(async (tx) => {
      const pending = await tx
        .updateTable('tasks')
        .set({ status: 'CANCELLED', cancel_requested_at: now, finished_at: now, updated_at: now })
        .where('id', '=', id)
        .where('status', '=', 'PENDING')
        .returning('id')
        .executeTakeFirst();
      if (pending) {
        await tx
          .updateTable('task_targets')
          .set({ status: 'CANCELLED', finished_at: now })
          .where('task_id', '=', id)
          .where('status', '=', 'PENDING')
          .execute();
      } else
        await tx
          .updateTable('tasks')
          .set({ status: 'CANCEL_REQUESTED', cancel_requested_at: now, updated_at: now })
          .where('id', '=', id)
          .where('status', 'in', ['RUNNING', 'CANCEL_REQUESTED'])
          .execute();
    });
    this.cancellations.get(id)?.abort();
    if (reconcileGraph && row.idempotency_key?.startsWith(graphTaskKeyPrefix))
      await this.registry?.advanceGraphRuns(id)?.catch(() => undefined);
    return this.get(id);
  }
  context(task: Selectable<TasksTable>, signal: AbortSignal): TaskExecutionContext {
    const owner = task.lease_owner!;
    const queued = isQueuedOperation(task.task_type);
    const perTargetLog = task.task_type === 'COMMAND' || task.task_type === 'OPERATION_PLAN';
    const tryStartTargets = (serverIds: readonly string[]) =>
      this.database.db.transaction().execute(async (tx) => {
        if (signal.aborted || !(await lockTaskLease(tx, task.id, owner)))
          throw new TaskLeaseUnavailableError();
        const targets = await tx
          .selectFrom('task_targets')
          .select(['id', 'server_id'])
          .select(inheritsServerSlot(task.id, sql.ref('task_targets.server_id')).as('inherited'))
          .where('task_id', '=', task.id)
          .where('server_id', 'in', serverIds)
          .where('status', '=', 'PENDING')
          .orderBy('server_id')
          .execute();
        if (!targets.length || targets.length !== serverIds.length)
          throw new TaskLeaseUnavailableError();
        if (queued) {
          const limit =
            (await this.settings?.get(undefined, tx))?.maxConcurrentFlowsPerServer ??
            defaultServerConcurrency;
          for (const target of targets) {
            if (
              !target.inherited &&
              !(await canAdmitServerWork(tx, target.server_id!, 'OPERATION', target.id, limit))
            )
              return;
          }
        }
        await tx
          .updateTable('task_targets')
          .set({ status: 'RUNNING', started_at: Date.now() })
          .where(
            'id',
            'in',
            targets.map((target) => target.id),
          )
          .execute();
        return new Map(targets.map((target) => [target.server_id!, target.id]));
      });
    const tryStartTarget = async (serverId: string) =>
      (await tryStartTargets([serverId]))?.get(serverId);
    const startTargetsTogether = async (serverIds: readonly string[]) => {
      while (!signal.aborted) {
        const ids = await tryStartTargets(serverIds);
        if (ids) return ids;
        await delay(250, undefined, { signal }).catch(() => undefined);
      }
      throw new TaskLeaseUnavailableError();
    };
    return {
      signal,
      leaseOwner: owner,
      ...(queued && { tryStartTarget, startTargetsTogether }),
      log: (text, serverId) => {
        if (perTargetLog && serverId)
          this.logStore.appendTarget(task.log_file_key!, serverId, text);
        this.logStore.append(
          task.id,
          task.log_file_key!,
          serverId ? `[${serverId}] ${text}` : text,
        );
      },
      startTarget: async (serverId) => (await startTargetsTogether([serverId])).get(serverId)!,
      finishTarget: (targetId, status, exitCode, error, sshFailure) =>
        this.database.db.transaction().execute(async (tx) => {
          if (!(await lockTaskLease(tx, task.id, owner, true))) return;
          await tx
            .updateTable('task_targets')
            .set({
              status,
              exit_code: exitCode,
              ...(sshFailure && { result_json: JSON.stringify({ sshFailure }) }),
              error_summary: error ?? null,
              finished_at: Date.now(),
            })
            .where('id', '=', targetId)
            .where('task_id', '=', task.id)
            .where('status', '=', 'RUNNING')
            .execute();
        }),
      startStep: (targetId, serverId, step, index) =>
        this.database.db.transaction().execute(async (tx) => {
          if (signal.aborted || !(await lockTaskLease(tx, task.id, owner)))
            throw new TaskLeaseUnavailableError();
          const id = randomUUID();
          await tx
            .insertInto('task_steps')
            .values({
              id,
              task_id: task.id,
              task_target_id: targetId,
              execution_target_key: serverId,
              step_key: step.key ?? `${index + 1}:${step.name}`,
              step_order: index,
              step_type: 'SSH_COMMAND',
              status: 'RUNNING',
              input_json: JSON.stringify({ name: step.name, timeout: step.timeout }),
              started_at: Date.now(),
            })
            .execute();
          return id;
        }),
      finishStep: (stepId, status, exitCode, error) =>
        this.database.db.transaction().execute(async (tx) => {
          if (!(await lockTaskLease(tx, task.id, owner, true))) return;
          await tx
            .updateTable('task_steps')
            .set({
              status,
              exit_code: exitCode,
              result_json: error ? JSON.stringify({ error }) : null,
              finished_at: Date.now(),
            })
            .where('id', '=', stepId)
            .where('task_id', '=', task.id)
            .where('status', '=', 'RUNNING')
            .execute();
        }),
    };
  }
}
