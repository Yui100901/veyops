import { BadRequestException, ForbiddenException, Injectable } from '@nestjs/common';
import { createHash } from 'node:crypto';
import { AiRepository } from './ai.repository';
import { AiActionRuleDto, AiMode, AiPolicyDto } from './ai.dto';
import { CurrentUser } from '../auth/auth.decorators';
import { ProjectsService } from '../projects/projects.service';
import { AuditService } from '../audit/audit.service';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { AiHistoryAccess } from './ai-history-access';

export interface AiScope {
  serverIds?: string[];
  projectIds?: string[];
  repositoryIds?: string[];
  approvedPipelineHashes?: string[];
  allowedActions?: string[];
  deniedActions?: string[];
  requireConfirmActions?: string[];
  actionRules?: AiActionRuleDto[];
}
export interface AiPolicy extends AiScope {
  mode: AiMode;
  projectId?: string;
}
export interface AiPolicySnapshot {
  system: AiPolicy;
  project?: AiPolicy;
  mode: AiMode;
  modeCeiling?: AiMode;
  conversationBound?: boolean;
}
const modes: AiMode[] = ['READ_ONLY', 'CONFIRM', 'FULL_CONTROL'];
function limitedMode(requested: AiMode, ceiling: AiMode) {
  return modes[Math.min(modes.indexOf(requested), modes.indexOf(ceiling))]!;
}
export interface AiActionScope {
  action: string;
  payload?: Record<string, unknown>;
  serverIds: string[];
  projectId?: string;
  repositoryId?: string;
  sourceRepositoryIds?: string[];
  aiApprovalHash?: string;
}
const validActions = new Set([
  'list_server_images',
  'browse_image_registry',
  'manage_image',
  'advise_project',
  'list_project_resources',
  'draft_execution_graph',
  'suggest_operation_plan',
  'list_operation_plans',
  'execute_command',
  'run_pipeline',
  'run_execution_flow',
  'list_execution_flows',
  'inspect_servers',
  'initialize_component',
  'diagnose_deployment',
  'publish_source_branch',
  'open_pull_request',
  'draft_source_change',
  'list_servers',
  'list_projects',
  'list_tasks',
  'get_task',
  'get_project',
  'query_pipeline',
  'draft_pipeline',
  'analyze_repository_deployment',
  'draft_operation_plan',
  'get_operation_plan',
]);
@Injectable()
export class AiPolicyService {
  constructor(
    private readonly repository: AiRepository,
    private readonly projects: ProjectsService,
    private readonly audit: AuditService,
  ) {}
  async historyAccessKey(user: CurrentUser, db?: Kysely<Database>) {
    return (await this.historyAccess(user, db)).key;
  }
  async historyAccess(
    user: CurrentUser,
    db?: Kysely<Database>,
  ): Promise<AiHistoryAccess & { policyOrder: string[] }> {
    const [rows] = await Promise.all([
      this.repository.policies(db),
      this.repository.assertCurrentActor(user, db),
    ]);
    // An assistant answer may combine several earlier tool outputs. Reuse it only under the same grants.
    const policies = rows
      .sort((a, b) => a.scope_key.localeCompare(b.scope_key))
      .map((row) => [row.scope_key, row.mode, row.scope_json]);
    const key = createHash('sha256')
      .update(JSON.stringify([user.id, user.role, policies]))
      .digest('hex');
    return {
      key,
      policyOrder: policies.map(([scope]) => scope),
      role: user.role,
      policies: rows.map(this.policyFromRow),
    };
  }
  private policyFromRow(row: {
    scope_json: string;
    mode: string;
    project_id: string | null;
  }): AiPolicy {
    return {
      ...(JSON.parse(row.scope_json) as AiScope),
      mode: row.mode as AiMode,
      ...(row.project_id && { projectId: row.project_id }),
    };
  }
  private async configuredPolicies(db?: Kysely<Database>) {
    const rows = await this.repository.policies(db);
    return rows.map(this.policyFromRow);
  }
  async list(db?: Kysely<Database>) {
    const policies = await this.configuredPolicies(db);
    const system = policies.find((p) => !p.projectId);
    return {
      systemConfigured: Boolean(system),
      system: system ?? { mode: 'CONFIRM' as AiMode },
      projects: policies.filter((r) => r.projectId),
    };
  }
  async update(input: AiPolicyDto, user: CurrentUser) {
    if (user.role !== 'ADMIN') throw new ForbiddenException('仅管理员可修改 AI 策略');
    for (const values of [input.allowedActions, input.deniedActions, input.requireConfirmActions]) {
      if (values?.some((a) => !validActions.has(a)))
        throw new BadRequestException('AI 策略包含未注册的操作类型');
    }
    if (input.projectId) await this.projects.get(input.projectId);
    if (
      input.actionRules?.some(
        (rule) =>
          (rule.action === 'publish_source_branch' || rule.action === 'open_pull_request') &&
          (rule.serverId || rule.minimumTargets),
      )
    )
      throw new BadRequestException('仓库写入规则仅支持按角色限制');
    if (input.mode === 'FULL_CONTROL' && !input.serverIds?.length)
      throw new BadRequestException('完全控制模式必须明确指定授权服务器范围');
    await this.repository.setPolicy(input);
    await this.audit.record(user.id, 'ai.policy.update', 'ai_policy', input.projectId || 'system', {
      mode: input.mode,
    });
    return this.list();
  }
  async resetProject(projectId: string, user: CurrentUser) {
    if (user.role !== 'ADMIN') throw new ForbiddenException('仅管理员可修改 AI 策略');
    await this.projects.get(projectId);
    await this.repository.deleteProjectPolicy(projectId);
    await this.audit.record(user.id, 'ai.policy.inherit', 'ai_policy', projectId);
    return this.list();
  }
  async snapshot(projectId?: string, db?: Kysely<Database>): Promise<AiPolicySnapshot> {
    return (await this.projectSnapshots(db))(projectId);
  }
  async projectSnapshots(db?: Kysely<Database>) {
    const all = await this.configuredPolicies(db);
    const byId = new Map(all.map((policy) => [policy.projectId, policy]));
    const configuredSystem = byId.get(undefined);
    const system = configuredSystem ?? { mode: 'CONFIRM' as AiMode };
    return (projectId?: string): AiPolicySnapshot => {
      const project = projectId ? byId.get(projectId) : undefined;
      return {
        system,
        ...(project && { project }),
        mode: project?.mode ?? system.mode,
        modeCeiling: limitedMode(
          configuredSystem?.mode ?? 'FULL_CONTROL',
          project?.mode ?? 'FULL_CONTROL',
        ),
      };
    };
  }
  forConversation(
    snapshot: AiPolicySnapshot,
    mode: AiMode,
    role: CurrentUser['role'],
  ): AiPolicySnapshot {
    return {
      ...snapshot,
      conversationBound: true,
      mode:
        role === 'VIEWER' ? 'READ_ONLY' : limitedMode(mode, snapshot.modeCeiling ?? 'FULL_CONTROL'),
    };
  }
  allowedRepository(repositoryId: string, snapshot: AiPolicySnapshot) {
    return this.scopes(snapshot).every(
      ({ repositoryIds }) => !repositoryIds || repositoryIds.includes(repositoryId),
    );
  }
  assertRepository(repositoryId: string, snapshot: AiPolicySnapshot) {
    if (!this.allowedRepository(repositoryId, snapshot))
      throw new ForbiddenException('仓库不在 AI 授权范围内');
  }
  scopes(snapshot: AiPolicySnapshot): AiPolicy[] {
    return [snapshot.system, ...(snapshot.project ? [snapshot.project] : [])];
  }
  assertRead(
    action: string,
    snapshot: AiPolicySnapshot,
    projectId?: string,
    serverIds: string[] = [],
  ) {
    for (const scope of this.scopes(snapshot)) {
      if (scope.deniedActions?.includes(action))
        throw new ForbiddenException('操作被 AI 全局或项目策略禁止');
      if (projectId && scope.projectIds && !scope.projectIds.includes(projectId))
        throw new ForbiddenException('项目不在 AI 授权范围内');
      if (scope.serverIds && serverIds.some((id) => !scope.serverIds!.includes(id)))
        throw new ForbiddenException('批量目标包含未授权服务器，已拒绝整个操作');
    }
  }
  evaluate(
    user: CurrentUser,
    input: AiActionScope,
    snapshot: AiPolicySnapshot,
  ): 'ALLOW' | 'REQUIRE_CONFIRM' {
    if (!['ADMIN', 'OPERATOR'].includes(user.role))
      throw new ForbiddenException('当前用户角色不能执行服务器操作');
    this.assertRead(input.action, snapshot, input.projectId, input.serverIds);
    if (snapshot.mode === 'READ_ONLY')
      throw new ForbiddenException('AI 只读模式禁止执行命令或部署');
    const targetCount = new Set(input.serverIds).size;
    const rules = this.scopes(snapshot)
      .flatMap((scope) => scope.actionRules ?? [])
      .filter(
        (rule) =>
          rule.action === input.action &&
          (!rule.role || rule.role === user.role) &&
          (!rule.serverId || input.serverIds.includes(rule.serverId)) &&
          (!rule.minimumTargets || targetCount >= rule.minimumTargets),
      );
    if (rules.some((rule) => rule.effect === 'DENY'))
      throw new ForbiddenException('该操作命中 AI 条件禁止规则');
    for (const scope of this.scopes(snapshot)) {
      if (scope.allowedActions && !scope.allowedActions.includes(input.action))
        throw new ForbiddenException('操作类型不在 AI 授权范围内');
    }
    if (input.repositoryId) this.assertRepository(input.repositoryId, snapshot);
    for (const id of input.sourceRepositoryIds ?? []) this.assertRepository(id, snapshot);
    const sourceWrite =
      input.action === 'publish_source_branch' || input.action === 'open_pull_request';
    if (input.action === 'run_execution_flow') {
      if (!input.projectId) throw new BadRequestException('执行流必须明确指定项目');
      return 'REQUIRE_CONFIRM';
    }
    if (sourceWrite && (!input.projectId || !input.repositoryId))
      throw new BadRequestException('AI 源代码写操作必须明确指定项目和仓库');
    if (!sourceWrite && !input.serverIds.length)
      throw new BadRequestException('AI 执行必须明确指定目标服务器');
    if (
      !sourceWrite &&
      snapshot.mode === 'FULL_CONTROL' &&
      !this.scopes(snapshot).some((s) => s.serverIds?.length)
    ) {
      if (snapshot.conversationBound) return 'REQUIRE_CONFIRM';
      throw new ForbiddenException('完全控制模式缺少明确的服务器授权范围');
    }
    if (
      snapshot.mode === 'CONFIRM' ||
      rules.some((rule) => rule.effect === 'CONFIRM') ||
      this.scopes(snapshot).some((s) => s.requireConfirmActions?.includes(input.action))
    )
      return 'REQUIRE_CONFIRM';
    if (sourceWrite)
      return this.scopes(snapshot).some((scope) =>
        scope.repositoryIds?.includes(input.repositoryId!),
      )
        ? 'ALLOW'
        : 'REQUIRE_CONFIRM';
    if (input.action === 'initialize_component' || input.action === 'inspect_servers')
      return 'ALLOW';
    if (
      input.action === 'manage_image' &&
      ['PULL', 'MIGRATE', 'EXPORT'].includes(String(input.payload?.operation))
    )
      return 'ALLOW';
    if (input.action === 'run_pipeline' && input.aiApprovalHash) {
      const definitions = this.scopes(snapshot).flatMap((scope) =>
        scope.approvedPipelineHashes ? [scope.approvedPipelineHashes] : [],
      );
      if (
        definitions.length &&
        definitions.every((hashes) => hashes.includes(input.aiApprovalHash!))
      )
        return 'ALLOW';
    }
    return 'REQUIRE_CONFIRM';
  }
  allowedServer(id: string, snapshot: AiPolicySnapshot) {
    return this.scopes(snapshot).every((s) => !s.serverIds || s.serverIds.includes(id));
  }
  allowedProject(id: string, snapshot: AiPolicySnapshot) {
    return this.scopes(snapshot).every((s) => !s.projectIds || s.projectIds.includes(id));
  }
}
