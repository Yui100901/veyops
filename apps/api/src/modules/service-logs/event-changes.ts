import { BadRequestException, ForbiddenException, NotFoundException } from '@nestjs/common';
import { sql } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Role } from '../auth/auth.decorators';
import { monitorEventQuery } from './monitor-activity';

type Entry = {
  key: string;
  kind: string;
  relation: string;
  started: number;
  finished: number | null;
  at: number;
  actor: string | null;
  origin: string;
  target: string;
  status: string;
  ref: string;
  project: string | null;
  host: string | null;
  task: string | null;
  instance: string | null;
  type: string | null;
};
export async function eventChanges(
  store: DatabaseService,
  id: string,
  role: Role,
  minutes: number,
  scope: string,
  cursor?: string,
) {
  if (![10, 30, 120, 1440].includes(minutes) || !['service', 'host'].includes(scope))
    throw new BadRequestException('时间窗或范围无效');
  if (scope === 'host' && role === 'VIEWER') throw new ForbiddenException('主机范围需要运维权限');
  const db = store.db;
  const event = await monitorEventQuery(db)
    .select([
      'e.created_at',
      'e.instances_json',
      'l.server_id',
      'l.id as location',
      'l.type',
      'm.project_id',
      'm.service_id',
    ])
    .where('e.id', '=', id)
    .executeTakeFirst();
  if (!event) throw new NotFoundException('告警已不可用');
  const observed = (JSON.parse(event.instances_json) as { id: string }[])
    .map((x) => x.id)
    .filter((x) => typeof x === 'string');
  const directRuntime = observed.length
    ? sql`o.server_id=${event.server_id} and o.type=${event.type} and o.instance_id in (${sql.join(observed)})`
    : sql`1=0`;
  const linkedRuntime = sql`exists(select 1 from runtime_change_links link where link.operation_id=o.id and (link.location_id=${event.location} or (link.project_id=${event.project_id} and link.service_id=${event.service_id})))`;
  const from = event.created_at - minutes * 60000;
  const m = cursor?.match(/^(\d{1,16})\.(\d{1,16})\.([drtx]-[a-f0-9-]{36})$/);
  const until = Math.min(event.created_at + minutes * 60000, Date.now());
  if (cursor && (!m || +m[1] > until || +m[1] < from || +m[2] > +m[1] || +m[2] < from))
    throw new BadRequestException('时间线游标无效');
  const to = m ? +m[1] : until;
  const page = m ? sql`and (at<${+m[2]} or (at=${+m[2]} and key<${m[3]}))` : sql``;
  const hostScope = scope === 'host' ? 1 : 0;
  const flowStarted = sql`coalesce(r.execution_admitted_at, (
    select min(n.started_at) from execution_node_runs n where n.run_id = r.id
  ))`;
  const taskOrigin = sql`case when exists (
    select 1 from operation_schedule_runs sc where sc.task_id = t.id
  ) then 'SCHEDULED' else coalesce((
    select f.trigger_type from execution_node_runs n
    join execution_flow_runs f on f.id = n.run_id where n.task_id = t.id limit 1
  ), t.origin) end`;
  // Apply stable relation and time predicates in each source. Task audit rows enrich the
  // resulting page and cannot create a second timeline entry for the same operation.
  const result =
    await sql<Entry>`with changes(key,kind,relation,started,finished,actor,origin,target,status,ref,project,host,task,instance,type) as (
 select 'r-'||o.id,o.action,case when ${directRuntime} then 'INSTANCE' when ${linkedRuntime} then 'SERVICE' else 'HOST' end,o.created_at,cast(null as bigint),u.username,'USER',o.name,o.status,o.id,cast(null as text),o.server_id,cast(null as text),o.instance_id,o.type
 from runtime_operations o left join users u on u.id=o.actor_id
 where o.created_at between ${from} and ${to} and ((${hostScope}=1 and o.server_id=${event.server_id}) or (${directRuntime}) or ${linkedRuntime})
 union all
 select 'd-'||d.id,case when d.rollback_of_deployment_id is null then 'DEPLOY' else 'ROLLBACK' end,
 case when p.project_id=${event.project_id} and d.service_id=${event.service_id} then 'SERVICE' else 'HOST' end,
 d.started_at,d.finished_at,u.username,p.trigger_type,coalesce(x.server_name_snapshot,h.name,'未知'),d.status,t.id,p.project_id,d.server_id,t.id,null,null
 from deployment_records d join pipeline_runs p on p.id=d.pipeline_run_id join tasks t on t.id=p.task_id
 left join users u on u.id=t.created_by left join servers h on h.id=d.server_id left join task_targets x on x.id=d.task_target_id
 where t.deleted_at is null and d.started_at is not null and (d.started_at between ${from} and ${to} or d.finished_at between ${from} and ${to})
 and ((p.project_id=${event.project_id} and d.service_id=${event.service_id}) or (${hostScope}=1 and d.server_id=${event.server_id}))
 union all
 select 't-'||x.id,case when c.id is not null then case when c.restore_of is null then 'CONFIG_APPLY' else 'CONFIG_RESTORE' end else t.task_type end,
 case when a.id is not null then 'RESPONSE' when t.project_id=${event.project_id} and t.service_id=${event.service_id} then 'SERVICE' else 'HOST' end,
 x.started_at,x.finished_at,u.username,${taskOrigin},x.server_name_snapshot,coalesce(c.result,x.status),t.id,t.project_id,x.server_id,t.id,null,null
 from task_targets x join tasks t on t.id=x.task_id left join users u on u.id=t.created_by
 left join service_monitor_responses a on a.task_id=t.id and a.event_id=${id}
 left join config_file_changes c on c.task_id=x.task_id and c.server_id=x.server_id
 where t.deleted_at is null and t.task_type in ('COMMAND','OPERATION_PLAN','CONFIG_FILE') and x.started_at is not null
 and (x.started_at between ${from} and ${to} or x.finished_at between ${from} and ${to})
 and (a.id is not null or (t.project_id=${event.project_id} and t.service_id=${event.service_id}) or (${hostScope}=1 and x.server_id=${event.server_id}))
 union all
 select 'x-'||r.id,'FLOW','RESPONSE',${flowStarted},r.finished_at,u.username,coalesce(r.trigger_type,'USER'),r.flow_name,r.status,r.id,r.project_id,null,null,null,null
 from service_monitor_responses a join execution_flow_runs r on r.id=a.run_id left join users u on u.id=r.created_by
 where a.event_id=${id} and r.deleted_at is null and ${flowStarted} is not null and (${flowStarted} between ${from} and ${to} or r.finished_at between ${from} and ${to})
 ), timed as (select changes.*,case when finished between ${from} and ${to} then finished else started end as at from changes)
 select * from timed where at between ${from} and ${to} ${page} order by at desc,key desc limit 26`.execute(
      db,
    );
  const rows = result.rows.slice(0, 25);
  const ids = [...new Set(rows.flatMap((r) => (r.task ? [r.task] : [])))];
  const runtime = rows.filter((r) => r.key.startsWith('r-')).map((r) => r.ref);
  const opId =
    store.client === 'postgres'
      ? sql<string>`(details_json::jsonb ->> 'operationId')`
      : sql<string>`json_extract(details_json,'$.operationId')`;
  // Only administrative audit metadata is projected; never include raw audit details.
  const auditHost =
    store.client === 'postgres'
      ? sql<string | null>`(details_json::jsonb ->> 'serverId')`
      : sql<string | null>`json_extract(details_json,'$.serverId')`;
  const hosts = [...new Set(rows.flatMap((r) => (r.host ? [r.host] : [])))];
  const audits =
    role === 'ADMIN'
      ? await Promise.all([
          ids.length
            ? db
                .selectFrom('audit_logs')
                .select([
                  auditHost.as('auditHost'),
                  'resource_id as ref',
                  'action',
                  'created_at as at',
                  'id',
                ])
                .where('resource_type', '=', 'task')
                .where('resource_id', 'in', ids)
                .where('action', 'in', [
                  'pipeline.run',
                  'deployment.rollback',
                  'operation_plan.run',
                  'command.execute',
                  'config-file.confirm',
                  'config-file.result',
                  'config-file.restore',
                ])
                .orderBy('created_at')
                .execute()
            : [],
          runtime.length
            ? db
                .selectFrom('audit_logs')
                .select([
                  'resource_id as auditHost',
                  opId.as('ref'),
                  'action',
                  'created_at as at',
                  'id',
                ])
                .where('resource_type', '=', 'server')
                .where('resource_id', 'in', hosts)
                .where('action', 'like', 'runtime_service.%')
                .where(opId, 'in', runtime)
                .orderBy('created_at')
                .execute()
            : [],
        ])
      : [];
  return {
    from,
    to,
    items: rows.map((r) => ({
      key: r.key,
      kind: r.kind,
      relation: r.relation,
      at: r.at,
      started: r.started,
      finished: r.finished,
      origin: r.origin,
      actor: r.actor,
      target: r.target,
      status: r.status,
      href:
        r.kind === 'FLOW'
          ? '#/tasks/flows/' + r.project + '/' + r.ref
          : r.key.startsWith('r-')
            ? '#/service-management?' +
              new URLSearchParams({
                serverId: r.host!,
                type: r.type!,
                instanceId: r.instance!,
                operationId: r.ref,
              })
            : '#/tasks/' + r.ref,
      evidence: audits
        .flat()
        .filter(
          (a) => a.ref === r.ref && (a.action !== 'config-file.result' || a.auditHost === r.host),
        )
        .map(({ action, at, id }) => ({ action, at, id })),
    })),
    nextCursor: result.rows.length > 25 ? to + '.' + rows[24].at + '.' + rows[24].key : null,
  };
}
