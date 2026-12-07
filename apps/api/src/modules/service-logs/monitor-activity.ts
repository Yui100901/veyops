import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { NotificationsQuery } from '../notifications/notification.types';

export function monitorLocations(db: Kysely<Database>) {
  return db
    .selectFrom('service_log_sources as l')
    .innerJoin('service_monitors as m', 'm.id', 'l.monitor_id')
    .innerJoin('servers as h', 'h.id', 'l.server_id')
    .leftJoin('projects as p', 'p.id', 'm.project_id')
    .leftJoin('services as s', 's.id', 'm.service_id')
    .where('p.deleted_at', 'is', null)
    .where('s.archived_at', 'is', null);
}
const locationFields = [
  'm.id as monitorId',
  'm.name as monitorName',
  'l.id as locationId',
  'h.id as serverId',
  'h.name as serverName',
  'l.type',
  'm.project_id as projectId',
  'p.name as projectName',
  'm.service_id as serviceId',
] as const;
function events(db: Kysely<Database>) {
  return monitorLocations(db).innerJoin('service_monitor_events as e', 'e.location_id', 'l.id');
}
const eventFields = [
  ...locationFields,
  'e.id',
  'e.kind',
  'e.status',
  'e.level',
  'e.message',
  'e.created_at as createdAt',
] as const;

export async function monitorEvents(db: Kysely<Database>, limit: number, monitorId?: string) {
  return events(db)
    .select(eventFields)
    .$if(!!monitorId, (q) => q.where('m.id', '=', monitorId!))
    .orderBy('e.created_at', 'desc')
    .orderBy('e.id', 'desc')
    .limit(limit)
    .execute();
}
export async function monitorActivity(db: Kysely<Database>, limit: number) {
  const active = monitorLocations(db)
    .where('l.monitor_enabled', '=', 1)
    .where('l.removed_at', 'is', null)
    .where('h.is_active', '=', 1);
  const problems = active
    .innerJoin('service_monitor_observations as o', 'o.location_id', 'l.id')
    .where('o.status', 'not in', ['RUNNING', 'PENDING']);
  const [items, issues, total, monitored] = await Promise.all([
    monitorEvents(db, limit),
    problems
      .select([...locationFields, 'o.status', 'o.message', 'o.checked_at as checkedAt'])
      .orderBy('o.checked_at', 'desc')
      .orderBy('l.id')
      .limit(8)
      .execute(),
    problems.select((eb) => eb.fn.countAll().as('n')).executeTakeFirstOrThrow(),
    active.select((eb) => eb.fn.countAll().as('n')).executeTakeFirstOrThrow(),
  ]);
  return { items, issues, issueCount: Number(total.n), monitoredLocations: Number(monitored.n) };
}
export function monitorInbox(db: Kysely<Database>, userId: string) {
  return events(db)
    .innerJoin('service_monitor_notices as n', 'n.event_id', 'e.id')
    .where('n.user_id', '=', userId);
}
export async function monitorNotices(
  db: Kysely<Database>,
  userId: string,
  filters: NotificationsQuery,
) {
  let query = monitorInbox(db, userId).select([
    ...eventFields,
    's.name as serviceName',
    'n.id as noticeId',
    'n.read_at as readAt',
  ]);
  if (filters.projectId) query = query.where('m.project_id', '=', filters.projectId);
  if (filters.level) query = query.where('e.level', '=', filters.level);
  if (filters.unread !== undefined)
    query = query.where('n.read_at', filters.unread === 'true' ? 'is' : 'is not', null);
  const rows = await query
    .orderBy('e.created_at', 'desc')
    .orderBy('n.id', 'desc')
    .limit(200)
    .execute();
  return rows.map(({ noticeId, readAt, serviceName, ...event }) => ({
    id: noticeId,
    readAt,
    createdAt: event.createdAt,
    stage: 'SERVICE_MONITOR' as const,
    level: event.level,
    status: event.status,
    taskId: null,
    projectId: event.projectId,
    projectName: event.projectName,
    serviceId: event.serviceId,
    serviceName,
    environmentId: null,
    environmentName: null,
    mailStatus: null,
    monitorEvent: event,
  }));
}
