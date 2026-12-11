import type { RetiredCredentialPath } from './retired-credential-paths';
import { BadRequestException, Injectable, NotFoundException } from '@nestjs/common';
import type { Role } from '../auth/auth.decorators';
import { DatabaseService } from '../../core/database/database.service';
import {
  projectResourceReferences,
  type ProjectResourceState,
} from '../projects/project-resource-references';
import { operationProjectId } from '../projects/project-guards';
import { terminalTaskStatuses } from '../tasks/tasks.types';
import type { Config } from '../service-protection/service-protection-data';

const currentStates: ProjectResourceState[] = ['CONFIGURED', 'DRAFT', 'RUNNABLE', 'PENDING'];
const labels: Record<string, string> = {
  GRAPH: '执行入口',
  TRIGGER: '自动触发器',
  RUN: '执行流运行',
  TASK: '任务',
  VARIABLE: '变量',
  REPOSITORY: '项目仓库',
  SERVICE_REPOSITORY: '服务仓库',
  SERVICE_ENVIRONMENT: '服务配置',
};
export interface Usage {
  key: string;
  group: string;
  name: string;
  state: string;
  impact: string;
  paths: string[];
  href: string;
  canVerify?: boolean;
}
type BaseUsage = Omit<Usage, 'paths'>;
@Injectable()
export class CredentialUsage {
  constructor(private readonly database: DatabaseService) {}
  async read(role: Role, credentialId?: string, history = false, page = 1) {
    if (!Number.isSafeInteger(page) || page < 1 || page > 100000)
      throw new BadRequestException('分页无效');
    const db = this.database.db;
    const available = await db
      .selectFrom('credentials')
      .select('id')
      .where('type', '!=', 'ENVIRONMENT_VARIABLE')
      .$if(!!credentialId, (q) => q.where('id', '=', credentialId!))
      .execute();
    const consumers = new Map(available.map((c) => [c.id, new Map<string, Usage>()]));
    if (credentialId && !consumers.has(credentialId)) throw new NotFoundException('凭据不可见');
    const add = (cid: string | null, entry: BaseUsage, path: string) => {
      const uses = cid && consumers.get(cid);
      if (!uses || history !== (entry.state === 'HISTORY' || entry.state === 'DISABLED')) return;
      const existing = uses.get(entry.key);
      if (!existing) uses.set(entry.key, { ...entry, paths: credentialId ? [path] : [] });
      else if (credentialId && !existing.paths.includes(path)) existing.paths.push(path);
    };
    const hosts = await db
      .selectFrom('servers as s')
      .leftJoin('credentials as c', 'c.id', 's.credential_id')
      .select([
        's.id',
        's.name',
        's.credential_id',
        's.is_active',
        's.automatic_execution_credential_nonce',
        'c.nonce as activeNonce',
        'c.status as credentialStatus',
      ])
      .execute();
    const resources = new Map<string, { credential: string; name: string }[]>();
    function edge(type: string, id: string, credential: string | null, name: string) {
      if (!credential || !consumers.has(credential)) return;
      const key = type + '/' + id;
      const list = resources.get(key) ?? [];
      list.push({ credential, name });
      resources.set(key, list);
    }
    for (const h of hosts) {
      if (!h.is_active && role !== 'ADMIN') continue;
      const state = h.is_active ? 'CONFIGURED' : 'HISTORY';
      if (h.is_active) edge('SERVER', h.id, h.credential_id, h.name);
      add(
        h.credential_id,
        {
          key: 'server/' + h.id,
          group: '服务器',
          name: h.name,
          state,
          href: '#/servers?serverId=' + h.id,
          impact: h.is_active
            ? h.automatic_execution_credential_nonce
              ? h.credentialStatus === 'ACTIVE' &&
                h.automatic_execution_credential_nonce === h.activeNonce
                ? '轮换后需重新授权自动执行'
                : '自动执行授权已失效，请重新授权'
              : '轮换后需验证 SSH'
            : '仅历史',
          canVerify: Boolean(h.is_active) && role === 'ADMIN',
        },
        'SSH 登录',
      );
    }
    if (role !== 'VIEWER') {
      const [repos, registries, projects] = await Promise.all([
        db
          .selectFrom('repositories as r')
          .innerJoin('projects as p', 'p.id', 'r.project_id')
          .select([
            'r.id',
            'r.name',
            'r.project_id',
            'r.credential_id',
            'r.archived_at',
            'p.deleted_at',
            'p.name as project',
          ])
          .where('p.id', '!=', operationProjectId)
          .execute(),
        db.selectFrom('registries').select(['id', 'name', 'credential_id']).execute(),
        db
          .selectFrom('projects')
          .select(['id', 'name', 'deleted_at'])
          .where('id', '!=', operationProjectId)
          .execute(),
      ]);
      for (const r of repos) {
        const archived = r.archived_at !== null || r.deleted_at !== null;
        if (archived && role !== 'ADMIN') continue;
        if (!archived) edge('REPOSITORY', r.id, r.credential_id, r.name);
        add(
          r.credential_id,
          {
            key: 'repo/' + r.id,
            group: '项目仓库',
            name: r.project + ' / ' + r.name,
            state: archived ? 'HISTORY' : 'CONFIGURED',
            impact: archived ? '仅历史' : '同一 ID，需验证仓库访问',
            href: '#/projects/' + r.project_id + '/repositories?repositoryId=' + r.id,
            canVerify: !archived && role === 'ADMIN',
          },
          'Git 认证',
        );
      }
      if (role === 'ADMIN') {
        const sources = await db
          .selectFrom('git_sources')
          .select(['id', 'name', 'credential_id', 'enabled'])
          .where('credential_id', 'is not', null)
          .execute();
        for (const source of sources)
          add(
            source.credential_id,
            {
              key: 'git-source/' + source.id,
              group: 'Git 来源',
              name: source.name,
              state: 'CONFIGURED',
              impact: source.enabled ? '轮换后须刷新仓库摘要' : '来源已停用，仍绑定凭据',
              href: '#/settings/git-sources',
            },
            '发现仓库摘要',
          );
      }
      for (const r of registries) {
        edge('REGISTRY', r.id, r.credential_id, r.name);
        add(
          r.credential_id,
          {
            key: 'registry/' + r.id,
            group: '镜像仓库',
            name: r.name,
            state: 'CONFIGURED',
            impact: '同一 ID，需验证仓库访问',
            href: '#/images/registries',
            canVerify: role === 'ADMIN',
          },
          '镜像仓库认证',
        );
      }
      const variableSets = new Map<string, string>();
      if (role === 'ADMIN') {
        const vars = await db
          .selectFrom('project_environment_set_variables')
          .select(['id', 'environment_set_id', 'credential_id', 'key'])
          .where('credential_id', 'is not', null)
          .execute();
        for (const v of vars) {
          variableSets.set(v.id, v.environment_set_id);
          edge('ENVIRONMENT_SET', v.environment_set_id, v.credential_id, '变量集合 / ' + v.key);
        }
      }
      for (const p of projects) {
        if (role !== 'ADMIN' && (history || p.deleted_at !== null)) continue;
        if (!history && p.deleted_at !== null) continue;
        const refs = await projectResourceReferences(db, p.id, {
          states: history ? ['HISTORY'] : currentStates,
          historyLimit: 100,
        });
        for (const ref of refs) {
          if (
            role !== 'ADMIN' &&
            (ref.sourceKind !== 'GRAPH' ||
              !['SERVER', 'REPOSITORY', 'REGISTRY'].includes(ref.resourceType))
          )
            continue;
          if (ref.sourceKind === 'REPOSITORY' || ref.sourceKind === 'SERVICE_PROTECTION') continue;
          const ids =
            ref.resourceType === 'CREDENTIAL'
              ? [{ credential: ref.resourceId, name: '凭据绑定' }]
              : ref.state === 'HISTORY' || ref.state === 'PENDING'
                ? []
                : (resources.get(ref.resourceType + '/' + ref.resourceId) ?? []);
          const label =
            ref.flowName ?? ref.label ?? ref.nodeName ?? labels[ref.sourceKind] ?? ref.sourceKind;
          const params = new URLSearchParams({
            pane: ref.state === 'DRAFT' ? 'draft' : 'published',
          });
          if (ref.flowId) params.set('flow', ref.flowId);
          if (ref.version) params.set('version', String(ref.version));
          if (ref.nodeId) params.set('node', ref.nodeId);
          for (const i of ids)
            add(
              i.credential,
              {
                key: ref.taskId
                  ? 'task/' + ref.taskId
                  : [ref.sourceKind, ref.sourceId, ref.flowId ?? ref.nodeId ?? '', ref.state].join(
                      '/',
                    ),
                name: p.name + ' / ' + label + (ref.version ? ' · v' + ref.version : ''),
                group: labels[ref.sourceKind] ?? '项目资源',
                state: ref.state,
                href: variableSets.has(ref.sourceId)
                  ? '#/projects/' +
                    p.id +
                    '/environment-sets?environmentSetId=' +
                    variableSets.get(ref.sourceId)
                  : ref.serviceId &&
                      ['SERVICE_REPOSITORY', 'SERVICE_ENVIRONMENT', 'VARIABLE'].includes(
                        ref.sourceKind,
                      )
                    ? '#/projects/' + p.id + '/services?serviceId=' + ref.serviceId
                    : ref.taskId
                      ? '#/tasks/' + ref.taskId
                      : ref.runId
                        ? '#/tasks/flows/' + p.id + '/' + ref.runId
                        : ref.sourceKind === 'VARIABLE'
                          ? '#/projects/' + p.id + '/configuration'
                          : '#/projects/' + p.id + '/execution-graph?' + params,
                impact:
                  ref.state === 'HISTORY'
                    ? '仅历史'
                    : ref.viaGroupId || ref.viaTargetId
                      ? '动态成员，可能影响'
                      : ref.sourceKind === 'TRIGGER'
                        ? '轮换后核对授权'
                        : '继续引用同一 ID',
              },
              [i.name, ref.viaGroupName, ref.viaTargetName, ref.nodeName, ref.fieldId]
                .filter(Boolean)
                .join(' → '),
            );
        }
      }
      if (role === 'ADMIN') {
        if (history) {
          const versions = await db
            .selectFrom('execution_graph_versions as v')
            .innerJoin('execution_graphs as g', 'g.id', 'v.graph_id')
            .innerJoin('projects as p', 'p.id', 'g.project_id')
            .select(['v.id', 'v.version', 'v.credential_paths_json', 'g.project_id', 'p.name'])
            .where('v.credential_paths_json', 'is not', null)
            .where('p.id', '!=', operationProjectId)
            .execute();
          for (const v of versions)
            for (const b of JSON.parse(v.credential_paths_json!) as RetiredCredentialPath[]) {
              const params = new URLSearchParams({ pane: 'published', version: String(v.version) });
              if (b.flowId) params.set('flow', b.flowId);
              add(
                b.credentialId,
                {
                  key: ['GRAPH', v.id, b.flowId ?? b.nodeId ?? '', 'HISTORY'].join('/'),
                  group: '执行入口',
                  name: v.name + ' / ' + (b.flowName ?? '执行图') + ' · v' + v.version,
                  state: 'HISTORY',
                  impact: '仅历史 · 版本停用时的配置',
                  href: '#/projects/' + v.project_id + '/execution-graph?' + params,
                },
                b.path,
              );
            }
        }
        const configs = await db
          .selectFrom('service_protection_configs as cfg')
          .innerJoin('services as s', 's.id', 'cfg.service_id')
          .innerJoin('projects as p', 'p.id', 'cfg.project_id')
          .select([
            'cfg.config_json',
            'cfg.project_id',
            'cfg.service_id',
            's.name as service',
            'p.name as project',
            'p.deleted_at',
            's.archived_at',
          ])
          .execute();
        for (const r of configs) {
          const cfg = JSON.parse(r.config_json) as Config;
          const state = r.deleted_at || r.archived_at ? 'HISTORY' : 'CONFIGURED';
          const entry = {
            key: 'protection/' + r.service_id,
            group: '备份与验证',
            name: r.project + ' / ' + r.service,
            state,
            impact: state === 'HISTORY' ? '仅历史' : '轮换后重新核对数据保护授权',
            href:
              '#/projects/' +
              r.project_id +
              '/services?serviceId=' +
              r.service_id +
              '&panel=data-protection',
          };
          for (const [label, endpoint] of [
            ['业务源库', cfg.source],
            ['验证库', cfg.validation],
          ] as const) {
            if (endpoint) add(endpoint.credentialId, entry, label + ' · 数据库认证');
          }
          for (const [label, endpoint] of [
            ['源机', cfg.source],
            ['存储机', cfg.storage],
            ['验证机', cfg.validation],
          ] as const) {
            if (endpoint)
              add(endpoint.target.credentialId, entry, label + ' · SSH · ' + endpoint.target.name);
          }
        }
        const schedules = await db
          .selectFrom('operation_schedules')
          .select(['id', 'name', 'status', 'approved_targets_json'])
          .where('status', '!=', 'DELETED')
          .execute();
        for (const s of schedules) {
          if (history === (s.status === 'ENABLED')) continue;
          for (const id of (JSON.parse(s.approved_targets_json) as { ids: string[] }).ids ?? []) {
            for (const item of resources.get('SERVER/' + id) ?? [])
              add(
                item.credential,
                {
                  key: 'schedule/' + s.id,
                  group: '自动作业',
                  state: s.status === 'ENABLED' ? 'RUNNABLE' : 'DISABLED',
                  name: s.name,
                  impact:
                    s.status === 'ENABLED'
                      ? '原确认范围，轮换后需重新预览'
                      : '已暂停 · 按现有主机绑定列出重新启用时的可能影响',
                  href: '#/operations/schedules',
                },
                item.name,
              );
          }
        }
        const targets = await db
          .selectFrom('task_targets as x')
          .innerJoin('tasks as t', 't.id', 'x.task_id')
          .select(['x.credential_id_snapshot', 'x.server_name_snapshot', 't.id', 't.name'])
          .where('x.credential_id_snapshot', 'is not', null)
          .where('t.deleted_at', 'is', null)
          .where('t.status', history ? 'in' : 'not in', terminalTaskStatuses)
          .$if(!!credentialId, (q) => q.where('x.credential_id_snapshot', '=', credentialId!))
          .orderBy('t.created_at', 'desc')
          .orderBy('t.id')
          .orderBy('x.id')
          .$if(history, (q) => q.limit(500))
          .execute();
        for (const t of targets)
          add(
            t.credential_id_snapshot,
            {
              key: 'task/' + t.id,
              group: '任务快照',
              name: t.name,
              state: history ? 'HISTORY' : 'PENDING',
              impact: history ? '仅历史' : '执行已固定凭据版本，需核查',
              href: '#/tasks/' + t.id,
            },
            t.server_name_snapshot,
          );
      }
    }
    const summary = Object.fromEntries([...consumers].map(([id, rows]) => [id, rows.size]));
    const all = credentialId
      ? [...consumers.get(credentialId)!.values()].sort(
          (a, b) => a.group.localeCompare(b.group) || a.key.localeCompare(b.key),
        )
      : [];
    return { summary, items: all.slice((page - 1) * 25, page * 25), total: all.length };
  }
}
