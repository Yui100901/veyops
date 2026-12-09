import { BadRequestException } from '@nestjs/common';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import { deployedServicesForServers } from '../deployments/service-delivery-status';
import { projectResourceReferences } from '../projects/project-resource-references';
import { operationProjectId } from '../projects/project-guards';
import { upcomingTimes, type ScheduleTiming } from '../operation-schedules/operation-schedule-time';
import type { Config } from '../service-protection/service-protection-data';
import { monitorLocations } from './monitor-activity';

interface Evidence {
  serverId: string;
  source: string;
  name: string;
  detail: string;
  href: string;
  at?: number;
}
type Range = { startsAt: number; endsAt: number };
function firstInWindow(timing: ScheduleTiming, anchor: number, next: number | null, range: Range) {
  if (next === null || next >= range.endsAt) return;
  if (next >= range.startsAt) return next;
  const [at] = upcomingTimes(timing, anchor, range.startsAt - 1, 1);
  return at < range.endsAt ? at : undefined;
}
export async function maintenanceImpact(
  db: Kysely<Database>,
  ids: string[],
  range: Range,
  now = Date.now(),
) {
  if (!ids.length || ids.length > 250 || range.endsAt <= range.startsAt || range.endsAt <= now)
    throw new BadRequestException('请选择 1 至 250 台服务器及有效的预计时间段');
  const servers = await db
    .selectFrom('servers')
    .select(['id', 'name'])
    .where('id', 'in', ids)
    .where('is_active', '=', 1)
    .orderBy('name')
    .execute();
  if (servers.length !== ids.length) throw new BadRequestException('所选服务器已变化，请刷新');
  const selected = new Set(ids);
  const selectedServices = monitorLocations(db)
    .select((eb) => eb.fn.coalesce('m.service_id', 'm.id').as('serviceKey'))
    .where('l.removed_at', 'is', null)
    .where('l.server_id', 'in', ids);
  const [locations, tasks, probes, backups, deployments, schedules, projects, triggers] =
    await Promise.all([
      monitorLocations(db)
        .leftJoin('service_monitor_observations as o', 'o.location_id', 'l.id')
        .select([
          'l.id',
          'l.server_id',
          'h.name as host',
          'h.is_active',
          'l.monitor_enabled',
          'm.id as monitor',
          'm.service_id',
          'm.name',
          's.name as service',
          'o.status',
          'o.checked_at',
        ])
        .where('l.removed_at', 'is', null)
        .where((eb) => eb(eb.fn.coalesce('m.service_id', 'm.id'), 'in', selectedServices))
        .orderBy('m.name')
        .orderBy('h.name')
        .execute(),
      db
        .selectFrom('task_targets as x')
        .innerJoin('tasks as t', 't.id', 'x.task_id')
        .select(['x.server_id', 'x.status', 't.name', 't.id'])
        .where('x.server_id', 'in', ids)
        .where('x.status', 'in', ['PENDING', 'RUNNING'])
        .where('t.deleted_at', 'is', null)
        .where('t.status', 'in', ['PENDING', 'RUNNING', 'CANCEL_REQUESTED'])
        .execute(),
      db
        .selectFrom('address_probes as a')
        .innerJoin('service_addresses as l', 'l.id', 'a.address_id')
        .innerJoin('services as s', 's.id', 'l.service_id')
        .innerJoin('projects as p', 'p.id', 's.project_id')
        .select([
          'a.server_id',
          'a.address_id',
          'l.name',
          's.name as service',
          's.id',
          'p.id as project',
        ])
        .where('a.enabled', '=', 1)
        .where('a.server_id', 'in', ids)
        .where('s.archived_at', 'is', null)
        .where('p.deleted_at', 'is', null)
        .execute(),
      db
        .selectFrom('service_protection_configs as c')
        .innerJoin('services as s', 's.id', 'c.service_id')
        .innerJoin('projects as p', 'p.id', 's.project_id')
        .select(['s.id', 'p.id as project', 's.name', 'c.config_json', 'c.next_at'])
        .where('s.archived_at', 'is', null)
        .where('p.deleted_at', 'is', null)
        .execute(),
      deployedServicesForServers(db, ids),
      db
        .selectFrom('operation_schedules')
        .select(['id', 'name', 'config_json', 'approved_targets_json', 'next_run_at'])
        .where('status', '=', 'ENABLED')
        .execute(),
      db
        .selectFrom('projects')
        .select(['id', 'name'])
        .where('deleted_at', 'is', null)
        .where('id', '!=', operationProjectId)
        .execute(),
      db
        .selectFrom('execution_graph_triggers')
        .select(['id', 'name', 'kind', 'config_json', 'next_at'])
        .where('enabled', '=', 1)
        .execute(),
    ]);
  const evidence = new Map<string, Evidence>();
  const add = (row: Evidence) => {
    evidence.set(JSON.stringify(row), row);
  };
  const services = new Map<
    string,
    {
      name: string;
      positions: {
        serverId: string;
        host: string;
        affected: boolean;
        health: string;
        checkedAt: number | null;
        href: string;
      }[];
    }
  >();
  for (const l of locations) {
    const key = l.service_id ?? l.monitor;

    const service = services.get(key) ?? { name: l.service ?? l.name, positions: [] };
    const fresh =
      l.is_active && l.monitor_enabled && l.checked_at !== null && now - l.checked_at <= 90_000;
    const health = !fresh
      ? '未知'
      : l.status === 'RUNNING'
        ? '健康'
        : ['STOPPED', 'FAILED', 'RESTARTING', 'MISSING'].includes(l.status ?? '')
          ? '异常'
          : '未知';
    service.positions.push({
      serverId: l.server_id,
      host: l.host,
      affected: selected.has(l.server_id),
      health,
      checkedAt: l.checked_at,
      href: '#/service-management/' + l.monitor + '?locationId=' + l.id,
    });
    services.set(key, service);
  }
  for (const t of tasks)
    add({
      serverId: t.server_id!,
      source: '任务目标快照',
      name: t.name,
      detail: t.status === 'RUNNING' ? '正在运行' : '目标已确定，等待执行',
      href: '#/tasks/' + t.id,
    });
  for (const p of probes)
    add({
      serverId: p.server_id!,
      source: '周期地址探测',
      name: p.service + ' / ' + p.name,
      detail: '该主机是探测来源，下线期间可能缺少观测',
      href: '#/projects/' + p.project + '/services?serviceId=' + p.id + '&probe=' + p.address_id,
    });
  for (const d of deployments)
    add({
      serverId: d.serverId!,
      source: '部署记录',
      name: d.projectName + ' / ' + d.serviceName,
      detail: '在此主机有已生效的部署记录，实时状态以监控位置为准',
      href: '#/tasks/' + d.current.releaseTaskId,
    });
  for (const b of backups) {
    const config = JSON.parse(b.config_json) as Config;
    const at = config.cron
      ? firstInWindow(
          { type: 'CRON', cron: config.cron, timeZone: config.timeZone },
          0,
          b.next_at,
          range,
        )
      : undefined;
    for (const [name, target] of [
      ['业务备份源机', config.source],
      ['备份存储机', config.storage],
      ['备份验证机', config.validation],
    ] as const) {
      if (target && selected.has(target.target.id))
        add({
          serverId: target.target.id,
          source: '服务数据保护',
          name: b.name,
          detail:
            name +
            (name === '备份验证机'
              ? '，验证操作可能受影响'
              : at
                ? '，窗口内计划备份可能中断'
                : '，备份操作可能受影响'),
          at: name === '备份验证机' ? undefined : at,
          href:
            '#/projects/' + b.project + '/services?serviceId=' + b.id + '&panel=data-protection',
        });
    }
  }
  for (const s of schedules) {
    const confirmed = JSON.parse(s.approved_targets_json) as { ids: string[] };
    const hosts = confirmed.ids.filter((id) => selected.has(id));
    if (!hosts.length) continue;
    const cfg = JSON.parse(s.config_json) as { timing: ScheduleTiming; anchorAt: number };
    const at = firstInWindow(cfg.timing, cfg.anchorAt, s.next_run_at, range);
    if (at !== undefined)
      for (const id of hosts)
        add({
          serverId: id,
          source: '定时作业',
          name: s.name,
          detail: '按已确认目标推算，列出窗口内首次计划',
          at,
          href: '#/operations/schedules',
        });
  }
  const rules = new Map(triggers.map((t) => [t.id, t]));
  for (const project of projects) {
    const refs = await projectResourceReferences(db, project.id, {
      resourceType: 'SERVER',
      states: ['RUNNABLE'],
    });
    for (const r of refs) {
      if (!selected.has(r.resourceId)) continue;
      const rule = r.triggerId ? rules.get(r.triggerId) : undefined;
      let at: number | undefined;
      const candidate = Boolean(r.viaGroupId || r.viaTargetId);
      let detail = candidate ? '动态候选目标，实际选机待运行确认' : '手动入口可能使用该主机';
      if (rule?.kind === 'CRON') {
        const cfg = JSON.parse(rule.config_json) as {
          cron: string;
          timeZone: string;
          cronMode?: string;
        };
        at = firstInWindow(
          { type: 'CRON', cron: cfg.cron, timeZone: cfg.timeZone },
          0,
          rule.next_at,
          range,
        );
        if (at === undefined) continue;
        detail = cfg.cronMode === 'POLL' ? '窗口内首次轮询，仓库变更才触发' : '窗口内首次计划触发';
        if (candidate) detail += '，仅候选目标';
      } else if (rule) detail = rule.kind + ' 可能触发，实际时间和执行目标待确认';
      add({
        serverId: r.resourceId,
        source: rule ? '执行流触发器' : '可运行入口',
        name: project.name + ' / ' + (rule?.name ?? r.flowName ?? r.label ?? '执行流'),
        detail,
        at,
        href:
          '#/projects/' +
          project.id +
          '/execution-graph?pane=published&version=' +
          r.version +
          '&flow=' +
          encodeURIComponent(r.flowId ?? ''),
      });
    }
  }
  return {
    generatedAt: now,
    startsAt: range.startsAt,
    endsAt: range.endsAt,
    servers,
    services: [...services.values()],
    evidence: [...evidence.values()],
  };
}
