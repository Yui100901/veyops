import { BadRequestException, ConflictException, Injectable } from '@nestjs/common';
import { createHash } from 'node:crypto';
import type { Kysely, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import type { SavedTargetsTable } from '../../core/database/saved-target-migration';
import { lockProjectGraph } from '../projects/project-guards';
import { requireSavedTarget, savedTargetChanges, type SavedMember } from './saved-targets';
import { ExecutionOptionsDto, TargetSelectionDto } from './command.dto';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import type { CreateTaskInput } from '../tasks/tasks.types';
import {
  selectedServerIds,
  storedDeploymentSelection,
} from '../deployment-targets/deployment-selection';

@Injectable()
export class TargetResolver {
  constructor(private readonly database: DatabaseService) {}

  private async scopedTargets(input: TargetSelectionDto, db: Kysely<Database>) {
    const projectIds = [...new Set(input.projectIds)];
    const environmentIds = [...new Set(input.environmentIds)];
    if (projectIds.length) {
      const rows = await db
        .selectFrom('projects')
        .select('id')
        .where('id', 'in', projectIds)
        .where('deleted_at', 'is', null)
        .execute();
      if (rows.length !== projectIds.length) throw new BadRequestException('部分所选项目不存在');
    }
    if (environmentIds.length) {
      const rows = await db
        .selectFrom('environments as e')
        .innerJoin('projects as p', 'p.id', 'e.project_id')
        .select('e.id')
        .where('e.id', 'in', environmentIds)
        .where('p.deleted_at', 'is', null)
        .execute();
      if (rows.length !== environmentIds.length)
        throw new BadRequestException('部分所选环境不存在');
    }
    if (!projectIds.length && !environmentIds.length) return { legacyIds: [], serverIds: [] };
    const rows = await db
      .selectFrom('service_environment_configs as c')
      .innerJoin('environments as e', 'e.id', 'c.environment_id')
      .innerJoin('projects as p', 'p.id', 'e.project_id')
      .select(['c.target_id', 'c.target_selection_json'])
      .where('p.deleted_at', 'is', null)
      .where((eb) =>
        eb.or([
          ...(projectIds.length ? [eb('p.id', 'in', projectIds)] : []),
          ...(environmentIds.length ? [eb('e.id', 'in', environmentIds)] : []),
        ]),
      )
      .distinct()
      .orderBy('c.target_id')
      .execute();
    const serverIds: string[] = [],
      legacyIds: string[] = [];
    for (const row of rows) {
      const selection = storedDeploymentSelection(row.target_selection_json);
      if (selection) serverIds.push(...(await selectedServerIds(db, selection)));
      else if (row.target_id) legacyIds.push(row.target_id);
    }
    return { legacyIds, serverIds };
  }

  private async taggedServers(db: Kysely<Database>, tags: string[]) {
    const candidates = await db
      .selectFrom('servers')
      .select(['id', 'tags_json'])
      .where('is_active', '=', 1)
      .orderBy('id')
      .execute();
    return candidates
      .filter((server) => {
        const labels: string[] = JSON.parse(server.tags_json);
        return tags.every((tag) => labels.includes(tag));
      })
      .map((server) => server.id);
  }

  private async expandSaved(db: Kysely<Database>, rule: SavedTargetsTable) {
    const tags: string[] = JSON.parse(rule.tags_json);
    const includes: string[] = JSON.parse(rule.include_json);
    const excludes = new Set<string>(JSON.parse(rule.exclude_json));
    const explicit = includes.length
      ? await db
          .selectFrom('servers')
          .select('id')
          .where('id', 'in', includes)
          .where('is_active', '=', 1)
          .execute()
      : [];
    const ids = new Set(explicit.map((s) => s.id));
    if (tags.length) for (const id of await this.taggedServers(db, tags)) ids.add(id);
    return [...ids].filter((id) => !excludes.has(id)).sort();
  }

  private async selection(input: TargetSelectionDto, db: Kysely<Database>) {
    if (input.savedTargetId) {
      if (
        [
          input.serverIds,
          input.groupIds,
          input.tags,
          input.projectIds,
          input.environmentIds,
          input.deploymentTargetIds,
        ].some((s) => s?.length)
      )
        throw new BadRequestException('常用目标不能与其他目标选择条件混用');
      const rule = await requireSavedTarget(db, input.savedTargetId);
      return { rule, ids: await this.expandSaved(db, rule) };
    }
    return { rule: undefined, ids: await this.manualIds(input, db) };
  }

  private async manualIds(input: TargetSelectionDto, db: Kysely<Database>) {
    const ids = [...(input.serverIds ?? [])];
    for (const groupId of input.groupIds ?? []) {
      const group = await db
        .selectFrom('server_groups')
        .select('id')
        .where('id', '=', groupId)
        .executeTakeFirst();
      if (!group) throw new BadRequestException('所选服务器分组不存在');
      const members = await db
        .selectFrom('server_group_members as membership')
        .innerJoin('servers as server', 'server.id', 'membership.server_id')
        .select('membership.server_id')
        .where('membership.group_id', '=', groupId)
        .where('server.is_active', '=', 1)
        .orderBy('membership.server_id')
        .execute();
      ids.push(...members.map((member) => member.server_id));
    }
    const scoped = await this.scopedTargets(input, db);
    ids.push(...scoped.serverIds);
    for (const targetId of new Set([...(input.deploymentTargetIds ?? []), ...scoped.legacyIds])) {
      const target = await db
        .selectFrom('deployment_targets')
        .select('id')
        .where('id', '=', targetId)
        .executeTakeFirst();
      if (!target) throw new BadRequestException('所选部署目标不存在');
      const members = await db
        .selectFrom('deployment_target_servers')
        .select('server_id')
        .where('target_id', '=', targetId)
        .orderBy('sort_order')
        .execute();
      ids.push(...members.map((member) => member.server_id));
    }
    if (input.tags?.length) ids.push(...(await this.taggedServers(db, input.tags)));
    return [...new Set(ids)];
  }

  private async sshTargets(distinct: string[], db: Kysely<Database>) {
    if (!distinct.length) return [];
    if (distinct.length > 100) throw new BadRequestException('单次最多操作100台服务器');
    const targets = await db
      .selectFrom('servers as s')
      .leftJoin('credentials as c', 'c.id', 's.credential_id')
      .select([
        's.id',
        's.name',
        's.host',
        's.port',
        's.username',
        's.credential_id',
        's.host_key_fingerprint',
        'c.nonce',
        'c.status as credential_status',
        'c.type as credential_type',
      ])
      .where('s.is_active', '=', 1)
      .where('s.id', 'in', distinct)
      .execute();
    if (targets.length !== distinct.length)
      throw new BadRequestException('部分目标不可用，已拒绝整个批量操作');
    for (const target of targets) {
      if (
        !target.credential_id ||
        !target.host_key_fingerprint ||
        !target.nonce ||
        target.credential_status !== 'ACTIVE' ||
        !['SSH_PASSWORD', 'SSH_KEY'].includes(target.credential_type ?? '')
      )
        throw new BadRequestException(
          `请先为服务器 ${target.name} 配置 SSH 凭据和已确认的主机指纹`,
        );
    }
    // Keep the selection order instead of relying on an IN query's unspecified ordering.
    const byId = new Map(targets.map((target) => [target.id, target]));
    return distinct.map((id): SshTarget => {
      const target = byId.get(id)!;
      return {
        id,
        name: target.name,
        host: target.host,
        port: target.port,
        username: target.username,
        credentialId: target.credential_id,
        hostKeyFingerprint: target.host_key_fingerprint,
        credentialNonce: target.nonce!,
      };
    });
  }

  private async resolved(input: TargetSelectionDto, db: Kysely<Database>, allowEmptySaved = false) {
    const { ids, rule } = await this.selection(input, db);
    if (!ids.length && (!allowEmptySaved || !rule))
      throw new BadRequestException(
        rule
          ? '常用目标当前未匹配到启用的服务器，无法执行'
          : '请明确选择至少一台目标服务器；不会默认选择全部服务器',
      );
    const targets = await this.sshTargets(ids, db);
    return { rule, targets };
  }

  async resolve(input: TargetSelectionDto, db: Kysely<Database> = this.database.db) {
    return (await this.resolved(input, db)).targets;
  }

  private hash(targets: SshTarget[], rule?: SavedTargetsTable) {
    return createHash('sha256')
      .update(
        JSON.stringify(
          rule ? [rule.id, rule.tags_json, rule.include_json, rule.exclude_json, targets] : targets,
        ),
      )
      .digest('hex');
  }

  async preview(input: TargetSelectionDto, db: Kysely<Database> = this.database.db) {
    const { rule, targets } = await this.resolved(input, db, true);
    const members = targets.map(({ id, name, host }) => ({ id, name, host }));
    return {
      count: targets.length,
      targets: members,
      targetHash: this.hash(targets, rule),
      ...(rule && {
        savedTarget: {
          id: rule.id,
          name: rule.name,
          confirmedAt: rule.confirmed_at,
          ...savedTargetChanges(
            rule.confirmed_json ? (JSON.parse(rule.confirmed_json) as SavedMember[]) : null,
            members,
          ),
        },
      }),
    };
  }

  async confirmSavedSelection(
    tx: Transaction<Database>,
    input: TargetSelectionDto,
    expectedTargetHash: string | undefined,
  ) {
    if (!input.savedTargetId) return;
    await lockProjectGraph(tx);
    const targets = await this.resolveForExecution({ ...input, expectedTargetHash }, tx);
    await tx
      .updateTable('saved_targets')
      .set({
        confirmed_at: Date.now(),
        confirmed_json: JSON.stringify(targets.map(({ id, name, host }) => ({ id, name, host }))),
      })
      .where('id', '=', input.savedTargetId)
      .executeTakeFirstOrThrow();
  }

  async executionScope(input: TargetSelectionDto): Promise<CreateTaskInput['scope']> {
    if (
      input.savedTargetId ||
      input.serverIds?.length ||
      input.groupIds?.length ||
      input.tags?.length ||
      input.deploymentTargetIds?.length
    )
      return undefined;
    const environments = [...new Set(input.environmentIds)];
    const projects = [...new Set(input.projectIds)];
    if (environments.length === 1 && !projects.length) {
      const environment = await this.database.db
        .selectFrom('environments')
        .select('project_id')
        .where('id', '=', environments[0]!)
        .executeTakeFirst();
      if (!environment) throw new ConflictException('所选环境已变化，请重新预览确认');
      return { projectId: environment.project_id, environmentId: environments[0] };
    }
    if (!environments.length && projects.length === 1) return { projectId: projects[0] };
    return undefined;
  }

  async resolveForExecution(
    input: Partial<ExecutionOptionsDto>,
    db: Kysely<Database> = this.database.db,
  ) {
    if (
      !input.expectedTargetHash &&
      (input.savedTargetId ||
        input.groupIds?.length ||
        input.tags?.length ||
        input.deploymentTargetIds?.length ||
        input.projectIds?.length ||
        input.environmentIds?.length)
    )
      throw new BadRequestException('请先预览并确认批量目标');
    const { targets, rule } = await this.resolved(input, db);
    if (input.expectedTargetHash && this.hash(targets, rule) !== input.expectedTargetHash)
      throw new ConflictException('目标或 SSH 配置已变化，请重新预览确认');
    return targets;
  }
}
