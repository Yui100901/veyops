import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  Logger,
  NotFoundException,
} from '@nestjs/common';
import { createHash, randomUUID } from 'node:crypto';
import type { Insertable, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { AiActionProposalsTable, Database } from '../../core/database/schema';
import type { CurrentUser } from '../auth/auth.decorators';
import type { ResolvedAiContext } from './ai-context';
import type { PipelineDefinition } from '../pipelines/pipeline.types';
import { pipelineSourceRepositories } from '../pipelines/pipeline-node-config';
import type { TaskPayload } from '../tasks/tasks.types';
import type { AiContextDto, AiPolicyDto, AiConversationDto, AiResourceRef } from './ai.dto';
import { lockProjectGraph } from '../projects/project-guards';
import { taskSourceRepositoryIds } from './ai-task-repositories';

const contextRole = 'PAGE_CONTEXT';
const retryableTurn = JSON.stringify({ kind: 'model-request-failed' });
const completedTurn = JSON.stringify({ kind: 'model-request-complete' });
const interruptedTurn = JSON.stringify({ kind: 'model-request-interrupted' });
// Shared with the Go conversation deletion handler during mixed operation.
const chatLeaseMs = 120_000;
const chatKey = (id: string) => 'ai:chat:' + id;
export interface ChatLease {
  token: string;
  check(tx?: Transaction<Database>): Promise<void>;
  release(): Promise<void>;
}

export function turnReceipt(message: {
  role: string;
  content_json: string;
  tool_call_json: string | null;
}) {
  if (message.role !== 'USER') return {};
  const { requestId } = JSON.parse(message.content_json);
  if (!requestId) return {};
  if (message.tool_call_json === retryableTurn)
    return { turnState: 'RETRYABLE', retryRunId: requestId };
  if (message.tool_call_json === completedTurn) return { turnState: 'COMPLETED' };
  if (message.tool_call_json === interruptedTurn) return { turnState: 'INTERRUPTED' };
  return { turnState: 'RECEIVED' };
}

@Injectable()
export class AiRepository {
  constructor(private readonly database: DatabaseService) {}
  providers(db = this.database.db) {
    return db
      .selectFrom('ai_providers')
      .leftJoin('credentials', 'credentials.id', 'ai_providers.credential_id')
      .selectAll('ai_providers')
      .select('credentials.status as credential_status')
      .orderBy('ai_providers.created_at')
      .orderBy('ai_providers.id')
      .execute();
  }
  async provider(id: string, db = this.database.db) {
    const row = await db
      .selectFrom('ai_providers')
      .selectAll()
      .where('id', '=', id)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('AI Provider 不存在');
    return row;
  }
  activeProvider(db = this.database.db) {
    return db.selectFrom('ai_providers').selectAll().where('enabled', '=', 1).executeTakeFirst();
  }
  providerChange<T>(write: (tx: Transaction<Database>) => Promise<T>) {
    return this.database.db.transaction().execute(async (tx) => {
      // Take a write lock even when there is no active provider yet.
      const now = Date.now();
      await tx
        .insertInto('system_settings')
        .values({ key: 'ai:provider-selection-lock', value_json: '{}', updated_at: now })
        .onConflict((conflict) => conflict.column('key').doUpdateSet({ updated_at: now }))
        .execute();
      return write(tx);
    });
  }
  withPolicyLock<T>(callback: (tx: Transaction<Database>) => Promise<T>) {
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      return callback(tx);
    });
  }
  async assertCurrentActor(user: CurrentUser, db = this.database.db) {
    const actor = await db
      .selectFrom('users')
      .select(['role', 'status', 'must_change_password'])
      .where('id', '=', user.id)
      .executeTakeFirst();
    if (
      !actor ||
      actor.status !== 'ACTIVE' ||
      actor.must_change_password ||
      actor.role !== user.role
    )
      throw new ForbiddenException('用户权限已变化，请重新登录');
  }
  async policies(db = this.database.db) {
    return db.selectFrom('ai_permission_policies').selectAll().execute();
  }
  async setPolicy(input: AiPolicyDto) {
    const now = Date.now();
    const key = input.projectId ? `project:${input.projectId}` : 'system';
    const { mode, projectId, ...scope } = input;
    const values = { mode, scope_json: JSON.stringify(scope), updated_at: now };
    await this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      const current = await tx
        .insertInto('ai_permission_policies')
        .values({
          id: randomUUID(),
          scope_type: projectId ? 'PROJECT' : 'SYSTEM',
          scope_key: key,
          project_id: projectId ?? null,
          ...values,
          created_at: now,
        })
        .onConflict((c) =>
          c.column('scope_key').doUpdateSet((eb) => ({
            scope_json: eb.ref('ai_permission_policies.scope_json'),
          })),
        )
        .returning('scope_json')
        .executeTakeFirstOrThrow();
      // Older policy editors omit actionRules. Only an explicit array replaces these restrictions.
      const prior = JSON.parse(current.scope_json) as AiPolicyDto;
      await tx
        .updateTable('ai_permission_policies')
        .set({
          ...values,
          scope_json: JSON.stringify({
            ...scope,
            actionRules: scope.actionRules ?? prior.actionRules,
          }),
        })
        .where('scope_key', '=', key)
        .execute();
    });
  }
  deleteProjectPolicy(projectId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      return tx
        .deleteFrom('ai_permission_policies')
        .where('scope_type', '=', 'PROJECT')
        .where('project_id', '=', projectId)
        .execute();
    });
  }

  async resolveContext(
    input: AiContextDto,
    requestedProjectId: string | undefined,
    user: CurrentUser,
  ) {
    const db = this.database.db;
    const result: ResolvedAiContext = { input };
    switch (input.kind) {
      case 'REPOSITORY': {
        const repository = await db
          .selectFrom('repositories')
          .select('project_id')
          .where('id', '=', input.repositoryId!)
          .executeTakeFirst();
        if (!repository) throw new NotFoundException('AI 上下文仓库不存在');
        result.projectId = repository.project_id;
        result.repositoryId = input.repositoryId;
        result.serviceId = input.serviceId;
        break;
      }
      case 'SERVICE':
        result.serviceId = input.serviceId;
        break;
      case 'PIPELINE': {
        const pipeline = await db
          .selectFrom('pipelines')
          .innerJoin('pipeline_versions', (join) =>
            join
              .onRef('pipeline_versions.pipeline_id', '=', 'pipelines.id')
              .onRef('pipeline_versions.version', '=', 'pipelines.current_version'),
          )
          .select([
            'pipelines.project_id',
            'pipelines.service_id',
            'pipeline_versions.definition_json',
          ])
          .where('pipelines.id', '=', input.pipelineId!)
          .executeTakeFirst();
        if (!pipeline) throw new NotFoundException('AI 上下文流水线不存在');
        result.projectId = pipeline.project_id;
        result.serviceId = pipeline.service_id;
        const definition = JSON.parse(pipeline.definition_json) as PipelineDefinition;
        result.repositoryId = definition.repositoryId;
        result.sourceRepositoryIds = pipelineSourceRepositories(definition);
        break;
      }
      case 'TASK': {
        const task = await db
          .selectFrom('tasks')
          .select(['project_id', 'service_id', 'created_by', 'payload_json'])
          .where('id', '=', input.taskId!)
          .where('deleted_at', 'is', null)
          .executeTakeFirst();
        if (!task) throw new NotFoundException('AI 上下文任务不存在');
        if (!task.project_id && task.created_by !== user.id && user.role !== 'ADMIN')
          throw new ForbiddenException('无权读取该运维任务的 AI 上下文');
        result.projectId = task.project_id ?? undefined;
        result.serviceId = task.service_id ?? undefined;
        result.sourceRepositoryIds = taskSourceRepositoryIds(
          JSON.parse(task.payload_json) as TaskPayload,
        );
        result.serverIds = (
          await db
            .selectFrom('task_targets')
            .select('server_id')
            .where('task_id', '=', input.taskId!)
            .execute()
        ).map(({ server_id }) => server_id ?? 'deleted');
        break;
      }
      case 'OPERATION_PLAN':
        if (input.operationPlanId) {
          const plan = await this.resource(
            { kind: 'OPERATION_PLAN', id: input.operationPlanId },
            user,
          );
          result.projectId = plan.projectId ?? requestedProjectId;
        } else result.projectId = requestedProjectId;
        break;
      case 'COMMAND_TARGETS': {
        const serverIds = input.serverIds ?? [];
        const targets = await db
          .selectFrom('servers')
          .select(['id', 'name'])
          .where('id', 'in', serverIds)
          .where('is_active', '=', 1)
          .execute();
        if (targets.length !== serverIds.length)
          throw new NotFoundException('部分 AI 运维目标已移除或停用，请重新选择');
        result.commandTargets = targets;
        result.serverIds = serverIds;
        result.projectId = requestedProjectId;
        break;
      }
    }
    if (result.serviceId) {
      const service = await db
        .selectFrom('services')
        .select('project_id')
        .where('id', '=', result.serviceId)
        .executeTakeFirst();
      if (!service) throw new NotFoundException('AI 上下文服务不存在');
      if (result.projectId && result.projectId !== service.project_id)
        throw new ForbiddenException('AI 上下文服务与项目不一致');
      result.projectId = service.project_id;
    }
    if (requestedProjectId && requestedProjectId !== result.projectId)
      throw new ForbiddenException('AI 上下文与当前项目不一致');
    if (result.projectId) {
      const project = await db
        .selectFrom('projects')
        .select('id')
        .where('id', '=', result.projectId)
        .where('deleted_at', 'is', null)
        .executeTakeFirst();
      if (!project) throw new NotFoundException('AI 上下文项目不存在');
    }
    return result;
  }
  async conversation(id: string, userId: string, db = this.database.db) {
    const row = await db
      .selectFrom('ai_conversations')
      .selectAll()
      .where('id', '=', id)
      .where('user_id', '=', userId)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('对话不存在');
    return row;
  }
  async taskRepositoryScopes(ids: string[]) {
    const result = new Map<string, string[]>();
    if (!ids.length) return result;
    const rows = await this.database.db
      .selectFrom('tasks as task')
      .leftJoin('projects as project', 'project.id', 'task.project_id')
      .select(['task.id', 'task.payload_json'])
      .where('task.id', 'in', ids)
      .where('task.deleted_at', 'is', null)
      .where('project.deleted_at', 'is', null)
      .execute();
    for (const row of rows)
      result.set(row.id, taskSourceRepositoryIds(JSON.parse(row.payload_json) as TaskPayload));
    return result;
  }
  async resource(
    ref: AiResourceRef,
    user: CurrentUser,
  ): Promise<{
    name: string;
    projectId?: string;
    serverIds?: string[];
    sourceRepositoryIds?: string[];
  }> {
    const db = this.database.db;
    let item: { name: string; projectId?: string } | undefined;
    switch (ref.kind) {
      case 'PROJECT':
        item = await db
          .selectFrom('projects')
          .select(['name', 'id as projectId'])
          .where('id', '=', ref.id)
          .where('deleted_at', 'is', null)
          .executeTakeFirst();
        break;
      case 'SERVER':
        item = await db
          .selectFrom('servers')
          .select('name')
          .where('id', '=', ref.id)
          .where('is_active', '=', 1)
          .executeTakeFirst();
        break;
      case 'TASK': {
        const context = await this.resolveContext(
          { kind: 'TASK', taskId: ref.id },
          ref.projectId,
          user,
        );
        const task = await db
          .selectFrom('tasks')
          .select('name')
          .where('id', '=', ref.id)
          .where('deleted_at', 'is', null)
          .executeTakeFirstOrThrow();
        return {
          name: task.name,
          projectId: context.projectId,
          serverIds: context.serverIds,
          sourceRepositoryIds: context.sourceRepositoryIds,
        };
      }
      case 'OPERATION_PLAN': {
        const plan = await db
          .selectFrom('operation_plans as p')
          .innerJoin('operation_plan_versions as v', (join) =>
            join.onRef('v.plan_id', '=', 'p.id').onRef('v.version', '=', 'p.current_version'),
          )
          .select(['p.name', 'v.definition_json'])
          .where('p.id', '=', ref.id)
          .where('p.enabled', '=', 1)
          .executeTakeFirst();
        if (plan)
          item = {
            name: plan.name,
            projectId: (JSON.parse(plan.definition_json) as { projectId?: string }).projectId,
          };
        break;
      }
      default: {
        if (!ref.projectId) throw new BadRequestException('请指定资源所属的项目');
        const tables = {
          SERVICE: 'services',
          REPOSITORY: 'repositories',
          ARTIFACT_DEFINITION: 'project_artifact_definitions',
          ENVIRONMENT_SET: 'project_environment_sets',
        } as const;
        let query = db
          .selectFrom(tables[ref.kind])
          .select(['name', 'project_id as projectId'])
          .where('id', '=', ref.id)
          .where('project_id', '=', ref.projectId);
        if (ref.kind !== 'ARTIFACT_DEFINITION') query = query.where('archived_at', 'is', null);
        item = await query.executeTakeFirst();
      }
    }
    if (!item || (ref.projectId && ref.projectId !== item.projectId))
      throw new NotFoundException('所选资源不存在或不属于该项目');
    if (item.projectId && ref.kind !== 'PROJECT') {
      const project = await db
        .selectFrom('projects')
        .select('id')
        .where('id', '=', item.projectId)
        .where('deleted_at', 'is', null)
        .executeTakeFirst();
      if (!project) throw new NotFoundException('项目不存在');
    }
    return item;
  }
  async createConversation(
    userId: string,
    title: string,
    projectId?: string,
    context?: AiContextDto,
    settings: AiConversationDto = {},
  ) {
    const row = {
      id: randomUUID(),
      user_id: userId,
      title,
      project_id: projectId ?? null,
      permission_mode: settings.mode ?? ('READ_ONLY' as const),
      resources_json: JSON.stringify(settings.resources ?? []),
      created_at: Date.now(),
      updated_at: Date.now(),
    };
    await this.database.db.transaction().execute(async (tx) => {
      await tx.insertInto('ai_conversations').values(row).execute();
      if (context)
        await tx
          .insertInto('ai_messages')
          .values({
            id: randomUUID(),
            conversation_id: row.id,
            role: contextRole,
            content_json: JSON.stringify(context),
            created_at: row.created_at,
          })
          .execute();
    });
    return row;
  }
  async updateConversation(id: string, userId: string, settings: AiConversationDto) {
    return this.withPolicyLock(async (tx) => {
      const row = await tx
        .updateTable('ai_conversations')
        .set({
          title: settings.title,
          permission_mode: settings.mode,
          resources_json:
            settings.resources === undefined ? undefined : JSON.stringify(settings.resources),
          updated_at: Date.now(),
        })
        .where('id', '=', id)
        .where('user_id', '=', userId)
        .returningAll()
        .executeTakeFirst();
      if (!row) throw new NotFoundException('对话不存在');
      return row;
    });
  }
  private lockConversation(tx: Transaction<Database>, id: string, ownerId: string) {
    return tx
      .updateTable('ai_conversations')
      .set((eb) => ({ updated_at: eb.ref('updated_at') }))
      .where('id', '=', id)
      .where('user_id', '=', ownerId)
      .returning('id')
      .executeTakeFirst();
  }
  async claimChat(id: string, ownerId: string): Promise<ChatLease> {
    const key = chatKey(id);
    const token = randomUUID();
    const value = JSON.stringify(token);
    await this.database.db.transaction().execute(async (tx) => {
      if (!(await this.lockConversation(tx, id, ownerId)))
        throw new NotFoundException('对话不存在');
      const now = Date.now();
      const claimed = await tx
        .insertInto('system_settings')
        .values({ key, value_json: value, updated_at: now })
        .onConflict((c) =>
          c
            .column('key')
            .doUpdateSet({ value_json: value, updated_at: now })
            .where('system_settings.updated_at', '<=', now - chatLeaseMs),
        )
        .returning('key')
        .executeTakeFirst();
      if (!claimed) throw new ConflictException('该对话正在处理上一条消息');
    });
    // In write transactions keep the lease row locked through commit, including
    // automatic approval where the transaction has not locked the conversation.
    const renew = (db = this.database.db) => {
      const now = Date.now();
      return db
        .updateTable('system_settings')
        .set({ updated_at: now })
        .where('key', '=', key)
        .where('value_json', '=', value)
        .where('updated_at', '>', now - chatLeaseMs)
        .returning('key')
        .executeTakeFirst();
    };
    let refresh: Promise<unknown> | undefined;
    const timer = setInterval(() => {
      refresh ??= renew()
        .catch(() => {
          // The next model or tool call checks the live lease before dispatch.
        })
        .finally(() => {
          refresh = undefined;
        });
    }, chatLeaseMs / 4);
    timer.unref();
    return {
      token,
      check: async (tx) => {
        const owned = tx
          ? await renew(tx)
          : await this.database.db
              .selectFrom('system_settings')
              .select('key')
              .where('key', '=', key)
              .where('value_json', '=', value)
              .where('updated_at', '>', Date.now() - chatLeaseMs)
              .executeTakeFirst();
        if (!owned) throw new ConflictException('对话处理权已变化，请刷新会话');
      },
      release: async () => {
        clearInterval(timer);
        await refresh;
        await this.database.db
          .deleteFrom('system_settings')
          .where('key', '=', key)
          .where('value_json', '=', value)
          .execute()
          .catch(() => {
            // A completed turn must not look retryable due to a cleanup failure.
            Logger.warn('未能释放会话租约，将等待租约过期', 'AiRepository');
          });
      },
    };
  }
  async removeConversation(id: string, ownerId: string, tx: Transaction<Database>) {
    if (!(await this.lockConversation(tx, id, ownerId))) throw new NotFoundException('对话不存在');
    await tx
      .deleteFrom('system_settings')
      .where('key', '=', chatKey(id))
      .where('updated_at', '<=', Date.now() - chatLeaseMs)
      .execute();
    if (
      await tx
        .selectFrom('system_settings')
        .select('key')
        .where('key', '=', chatKey(id))
        .executeTakeFirst()
    )
      throw new ConflictException('助手正在回复，请在回复完成后删除会话');
    await tx
      .updateTable('ai_action_proposals')
      .set({ status: 'REJECTED', confirmed_by: ownerId, confirmed_at: Date.now() })
      .where('conversation_id', '=', id)
      .where('status', '=', 'PENDING')
      .execute();
    // Completed task and incident receipts keep their proposal IDs for auditing.
    await tx
      .updateTable('ai_action_proposals')
      .set({ conversation_id: null })
      .where('conversation_id', '=', id)
      .execute();
    await tx.deleteFrom('ai_messages').where('conversation_id', '=', id).execute();
    await tx
      .deleteFrom('ai_conversations')
      .where('id', '=', id)
      .where('user_id', '=', ownerId)
      .execute();
  }

  async addToolReceipt(
    conversationId: string,
    ownerId: string,
    content: unknown,
    lease?: ChatLease,
  ) {
    await this.database.db.transaction().execute(async (tx) => {
      if (!(await this.lockConversation(tx, conversationId, ownerId))) return;
      await lease?.check(tx);
      await this.addMessage(conversationId, 'TOOL', content, undefined, tx);
    });
  }

  conversations(userId: string) {
    return this.database.db
      .selectFrom('ai_conversations as conversation')
      .leftJoin('ai_messages as context', (join) =>
        join
          .onRef('context.conversation_id', '=', 'conversation.id')
          .on('context.role', '=', contextRole),
      )
      .selectAll('conversation')
      .select('context.content_json as context_json')
      .where('conversation.user_id', '=', userId)
      .orderBy('conversation.updated_at', 'desc')
      .execute();
  }
  async conversationContext(id: string): Promise<AiContextDto | undefined> {
    const row = await this.database.db
      .selectFrom('ai_messages')
      .select('content_json')
      .where('conversation_id', '=', id)
      .where('role', '=', contextRole)
      .executeTakeFirst();
    return row ? (JSON.parse(row.content_json) as AiContextDto) : undefined;
  }
  async messages(id: string, userId: string, audience: 'model' | 'user' = 'model') {
    const conversation = await this.conversation(id, userId);
    const rows = await this.database.db
      .selectFrom('ai_messages')
      .selectAll()
      .where('conversation_id', '=', id)
      .where('role', '!=', contextRole)
      .orderBy('created_at')
      .orderBy('id')
      .execute();
    const resourcesHash = createHash('sha256').update(conversation.resources_json).digest('hex');
    const pending = new Map<string, (typeof rows)[number]>();
    for (const row of rows) {
      if (!row.tool_call_json) continue;
      const meta = JSON.parse(row.tool_call_json);
      if (meta?.Kind !== 'tool-receipt-v1' && meta?.Kind !== 'tool-turn-v1') continue;
      // Focus changes constrain model replay. Reading history still requires the current grants.
      if (
        meta.Mode !== conversation.permission_mode ||
        (audience === 'model' && meta.ResourcesHash !== resourcesHash)
      ) {
        row.content_json = JSON.stringify({ accessKey: null, text: '' });
      } else if (meta.State === 'running') pending.set(meta.Proposal, row);
    }
    if (pending.size) {
      const proposals = await this.database.db
        .selectFrom('ai_action_proposals')
        .select(['id', 'status', 'task_id'])
        .where('conversation_id', '=', id)
        .where('created_by', '=', userId)
        .execute();
      for (const p of proposals) {
        const row = pending.get(p.id);
        if (row)
          row.content_json = JSON.stringify({
            ...JSON.parse(row.content_json),
            text: JSON.stringify({
              status: 'RECONCILE',
              proposalId: p.id,
              proposalStatus: p.status,
              ...(p.task_id && { taskId: p.task_id }),
            }),
          });
      }
    }
    return rows;
  }
  async addMessage(
    conversationId: string,
    role: string,
    content: unknown,
    toolCall?: unknown,
    db = this.database.db,
    id: string = randomUUID(),
  ) {
    const last = await db
      .selectFrom('ai_messages')
      .select('created_at')
      .where('conversation_id', '=', conversationId)
      .orderBy('created_at', 'desc')
      .limit(1)
      .executeTakeFirst();
    const at = Math.max(Date.now(), (last?.created_at ?? 0) + 1);
    await db
      .insertInto('ai_messages')
      .values({
        id,
        conversation_id: conversationId,
        role,
        content_json: JSON.stringify(content),
        tool_call_json: toolCall ? JSON.stringify(toolCall) : null,
        created_at: at,
      })
      .execute();
    await db
      .updateTable('ai_conversations')
      .set({ updated_at: at })
      .where('id', '=', conversationId)
      .execute();
    return id;
  }
  async startToolTurn(
    conversation: string,
    actor: string,
    id: string,
    text: string,
    lease: ChatLease,
    requestId?: string,
  ) {
    return this.database.db.transaction().execute(async (tx) => {
      if (!(await this.lockConversation(tx, conversation, actor)))
        throw new NotFoundException('对话不存在');
      await lease.check(tx);
      const previous = await tx
        .selectFrom('ai_messages')
        .select(['conversation_id', 'role', 'content_json', 'tool_call_json'])
        .where('id', '=', id)
        .executeTakeFirst();
      if (previous) {
        if (
          previous.conversation_id !== conversation ||
          previous.role !== 'USER' ||
          JSON.parse(previous.content_json).text !== text
        )
          throw new ConflictException('本轮请求标识已用于其他消息');
        if (previous.tool_call_json !== retryableTurn) return false;
        await tx
          .updateTable('ai_messages')
          .set({ tool_call_json: null })
          .where('id', '=', id)
          .execute();
        return true;
      }
      await this.addMessage(conversation, 'USER', { text, requestId }, undefined, tx, id);
      return true;
    });
  }
  async finishToolTurn(
    conversation: string,
    actor: string,
    run: string,
    content: unknown,
    scope: unknown,
    lease: ChatLease,
  ) {
    return this.database.db.transaction().execute(async (tx) => {
      if (!(await this.lockConversation(tx, conversation, actor)))
        throw new NotFoundException('对话不存在');
      await lease.check(tx);
      await this.addMessage(conversation, 'ASSISTANT', content, scope, tx);
      await tx
        .updateTable('ai_messages')
        .set({ tool_call_json: completedTurn })
        .where('conversation_id', '=', conversation)
        .where('role', '=', 'USER')
        .where('id', '=', run)
        .execute();
    });
  }
  async markToolTurnFailed(conversation: string, id: string, retryable: boolean) {
    await this.database.db
      .updateTable('ai_messages')
      .set({ tool_call_json: retryable ? retryableTurn : interruptedTurn })
      .where('id', '=', id)
      .where('conversation_id', '=', conversation)
      .where('role', '=', 'USER')
      .where('tool_call_json', 'is', null)
      .execute();
  }
  async createProposal(
    row: Insertable<AiActionProposalsTable>,
    conversationId?: string,
    lease?: ChatLease,
  ) {
    return this.database.db.transaction().execute(async (tx) => {
      if (conversationId) {
        if (!(await this.lockConversation(tx, conversationId, row.created_by)))
          throw new NotFoundException('对话不存在');
        await lease?.check(tx);
        if (await this.pendingProposal(conversationId, row.created_by, tx)) return false;
      }
      await tx
        .insertInto('ai_action_proposals')
        .values({ ...row, conversation_id: conversationId ?? null })
        .execute();
      return true;
    });
  }
  async proposal(id: string, userId: string) {
    const row = await this.database.db
      .selectFrom('ai_action_proposals')
      .selectAll()
      .where('id', '=', id)
      .where('created_by', '=', userId)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('操作提案不存在');
    return row;
  }
  pendingProposal(conversationId: string, ownerId: string, db = this.database.db) {
    return db
      .selectFrom('ai_action_proposals')
      .select('id')
      .where('conversation_id', '=', conversationId)
      .where('created_by', '=', ownerId)
      .where('status', '=', 'PENDING')
      .where('expires_at', '>', Date.now())
      .executeTakeFirst();
  }
  async proposals(userId: string, conversationId?: string) {
    await this.database.db
      .updateTable('ai_action_proposals')
      .set({ status: 'EXPIRED' })
      .where('created_by', '=', userId)
      .$if(Boolean(conversationId), (q) => q.where('conversation_id', '=', conversationId!))
      .where('status', '=', 'PENDING')
      .where('expires_at', '<=', Date.now())
      .execute();
    const rows = this.database.db
      .selectFrom('ai_action_proposals')
      .selectAll()
      .where('created_by', '=', userId)
      .orderBy('created_at', 'desc');
    return (
      conversationId ? rows.where('conversation_id', '=', conversationId) : rows.limit(100)
    ).execute();
  }
  async approve(id: string, userId: string, snapshot: unknown, db = this.database.db) {
    return db
      .updateTable('ai_action_proposals')
      .set({
        status: 'APPROVED',
        confirmed_by: userId,
        confirmed_at: Date.now(),
        policy_snapshot_json: JSON.stringify(snapshot),
      })
      .where('id', '=', id)
      .where('created_by', '=', userId)
      .where('status', '=', 'PENDING')
      .where('expires_at', '>', Date.now())
      .returning('id')
      .executeTakeFirst();
  }
  reject(id: string, userId: string) {
    return this.database.db
      .updateTable('ai_action_proposals')
      .set({ status: 'REJECTED', confirmed_by: userId, confirmed_at: Date.now() })
      .where('id', '=', id)
      .where('created_by', '=', userId)
      .where('status', '=', 'PENDING')
      .where('expires_at', '>', Date.now())
      .returning('id')
      .executeTakeFirst();
  }
  expire(id: string) {
    return this.database.db
      .updateTable('ai_action_proposals')
      .set({ status: 'EXPIRED' })
      .where('id', '=', id)
      .where('status', '=', 'PENDING')
      .where('expires_at', '<=', Date.now())
      .execute();
  }
  attachTask(id: string, taskId: string) {
    return this.database.db
      .updateTable('ai_action_proposals')
      .set({ task_id: taskId })
      .where('id', '=', id)
      .where('status', '=', 'APPROVED')
      .execute();
  }
  recordProposalPreview(id: string, preview: Record<string, unknown>, db = this.database.db) {
    return db
      .updateTable('ai_action_proposals')
      .set({ preview_json: JSON.stringify(preview) })
      .where('id', '=', id)
      .where('status', '=', 'APPROVED')
      .execute();
  }
  recordProposalFailure(id: string) {
    return this.database.db
      .updateTable('ai_action_proposals')
      .set({
        preview_json: JSON.stringify({
          executionError: '执行未完成，提案已消费；请到任务中心核查，禁止自动重试',
        }),
      })
      .where('id', '=', id)
      .execute();
  }
}
