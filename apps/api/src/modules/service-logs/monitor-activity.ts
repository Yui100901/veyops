import { BadRequestException } from '@nestjs/common';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { NotificationsQuery } from '../notifications/notification.types';

function allLocations(db: Kysely<Database>) {
  return db
    .selectFrom('service_log_sources as l')
    .innerJoin('service_monitors as m', 'm.id', 'l.monitor_id')
    .innerJoin('servers as h', 'h.id', 'l.server_id')
    .leftJoin('projects as p', 'p.id', 'm.project_id')
    .leftJoin('services as s', 's.id', 'm.service_id');
}
export function monitorLocations(db: Kysely<Database>) {
  return allLocations(db).where('p.deleted_at', 'is', null).where('s.archived_at', 'is', null);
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
export function monitorEventQuery(db: Kysely<Database>) {
  return monitorLocations(db)
    .innerJoin('service_monitor_events as e', 'e.location_id', 'l.id')
    .where('e.kind', '!=', 'HOST_RECOVERED');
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

type EventInstance = { id: string; name: string };
export async function monitorEvents(
  db: Kysely<Database>,
  limit: number,
  monitorId?: string,
  locationId?: string,
  cursor?: string,
  eventId?: string,
) {
  const position =
    typeof cursor === 'string' ? cursor.match(/^(\d{1,16})\.([\da-f-]{36})$/i) : null;
  if (cursor && (!position || !Number.isSafeInteger(Number(position[1]))))
    throw new BadRequestException('事件游标无效');
  const rows = await monitorEventQuery(db)
    .select([...eventFields, 'e.instances_json'])
    .$if(!!monitorId, (q) => q.where('m.id', '=', monitorId!))
    .$if(!!locationId, (q) => q.where('l.id', '=', locationId!))
    .$if(!!eventId, (q) => q.where('e.id', '=', eventId!))
    .$if(!!position, (q) =>
      q.where((eb) =>
        eb.or([
          eb('e.created_at', '<', Number(position![1])),
          eb.and([eb('e.created_at', '=', Number(position![1])), eb('e.id', '<', position![2]!)]),
        ]),
      ),
    )
    .orderBy('e.created_at', 'desc')
    .orderBy('e.id', 'desc')
    .limit(limit)
    .execute();
  return rows.map(({ instances_json, ...event }) => ({
    ...event,
    instances: JSON.parse(instances_json) as EventInstance[],
  }));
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
      .select((eb) =>
        eb
          .selectFrom('service_monitor_events as e')
          .select('e.id')
          .whereRef('e.location_id', '=', 'l.id')
          .whereRef('e.status', '=', 'o.status')
          .orderBy('e.created_at', 'desc')
          .orderBy('e.id', 'desc')
          .limit(1)
          .as('latestEventId'),
      )
      .orderBy('o.checked_at', 'desc')
      .orderBy('l.id')
      .limit(8)
      .execute(),
    problems.select((eb) => eb.fn.countAll().as('n')).executeTakeFirstOrThrow(),
    active.select((eb) => eb.fn.countAll().as('n')).executeTakeFirstOrThrow(),
  ]);
  return { items, issues, issueCount: Number(total.n), monitoredLocations: Number(monitored.n) };
}
function incidentMembers(db: Kysely<Database>) {
  return monitorLocations(db)
    .innerJoin('service_monitor_events as member', 'member.location_id', 'l.id')
    .where('member.kind', '=', 'UNREACHABLE');
}

export function monitorInbox(db: Kysely<Database>, userId: string) {
  return allLocations(db)
    .innerJoin('service_monitor_events as e', 'e.location_id', 'l.id')
    .innerJoin('service_monitor_notices as n', 'n.event_id', 'e.id')
    .where('n.user_id', '=', userId)
    .where((eb) =>
      eb.or([
        eb.and([eb('p.deleted_at', 'is', null), eb('s.archived_at', 'is', null)]),
        eb.exists(
          incidentMembers(db)
            .select('member.id')
            .where('member.host_event_id', '=', eb.ref('e.host_event_id')),
        ),
      ]),
    );
}
export async function monitorNotices(
  db: Kysely<Database>,
  userId: string,
  filters: NotificationsQuery,
) {
  let query = monitorInbox(db, userId)
    .leftJoin('service_monitor_host_outages as open', 'open.event_id', 'e.host_event_id')
    .leftJoin('incident_cases as ic', 'ic.anchor_id', 'e.host_event_id')
    .leftJoin('users as owner', 'owner.id', 'ic.owner_id')
    .select([
      ...eventFields,
      'e.host_event_id as root',
      'owner.username as handler',
      'ic.latest_note as note',
      'ic.latest_task as task',
      'ic.reviewed_at as reviewed',
      'open.event_id as activeRoot',
      's.name as serviceName',
      'n.id as noticeId',
      'n.read_at as readAt',
    ])
    .select((eb) => eb.fn.coalesce('n.delivered_at', 'e.created_at').as('deliveredAt'));
  if (filters.projectId) {
    const projectId = filters.projectId;
    query = query.where((eb) =>
      eb.or([
        eb.and([
          eb('m.project_id', '=', projectId),
          eb('p.deleted_at', 'is', null),
          eb('s.archived_at', 'is', null),
        ]),
        eb.exists(
          incidentMembers(db)
            .select('member.id')
            .where('m.project_id', '=', projectId)
            .where('member.host_event_id', '=', eb.ref('e.host_event_id')),
        ),
      ]),
    );
  }
  if (filters.level) query = query.where('e.level', '=', filters.level);
  if (filters.unread !== undefined)
    query = query.where('n.read_at', filters.unread === 'true' ? 'is' : 'is not', null);
  const rows = await query
    .orderBy('deliveredAt', 'desc')
    .orderBy('n.id', 'desc')
    .limit(200)
    .execute();
  const roots = [...new Set(rows.flatMap((row) => (row.root ? [row.root] : [])))];
  const members = roots.length
    ? await incidentMembers(db)
        .select([
          ...locationFields,
          'member.host_event_id as root',
          's.name as serviceName',
          'member.id as eventId',
          'member.message',
          'member.kind',
          'member.status',
          'member.level',
          'member.created_at as createdAt',
        ])
        .where((eb) =>
          eb(
            'member.id',
            '=',
            eb
              .selectFrom('service_monitor_events as first')
              .select('first.id')
              .whereRef('first.host_event_id', '=', 'member.host_event_id')
              .whereRef('first.location_id', '=', 'member.location_id')
              .where('first.kind', '=', 'UNREACHABLE')
              .orderBy('first.created_at')
              .orderBy('first.id')
              .limit(1),
          ),
        )
        .where('member.host_event_id', 'in', roots)
        .$if(!!filters.projectId, (q) => q.where('m.project_id', '=', filters.projectId!))
        .orderBy('m.name')
        .orderBy('l.id')
        .execute()
    : [];
  const byRoot = new Map<string, typeof members>();
  for (const member of members) {
    const group = byRoot.get(member.root!);
    if (group) group.push(member);
    else byRoot.set(member.root!, [member]);
  }
  return rows.map(
    ({
      noticeId,
      readAt,
      deliveredAt,
      root,
      handler,
      note,
      task,
      reviewed,
      activeRoot,
      serviceName,
      ...event
    }) => {
      const affected = root ? byRoot.get(root) : undefined;
      const representative =
        affected?.find((row) => row.locationId === event.locationId) ?? affected?.[0];
      // Keep historical receipts usable when their original project has been archived.
      const monitorEvent =
        representative &&
        (event.kind === 'HOST_RECOVERED' || event.locationId !== representative.locationId)
          ? {
              id: representative.eventId,
              kind: representative.kind,
              status: representative.status,
              level: representative.level,
              message: representative.message,
              createdAt: representative.createdAt,
              serverId: representative.serverId,
              serverName: representative.serverName,
              locationId: representative.locationId,
              monitorId: representative.monitorId,
              monitorName: representative.monitorName,
              type: representative.type,
              serviceId: representative.serviceId,
              projectId: representative.projectId,
              projectName: representative.projectName,
            }
          : event;
      return {
        id: noticeId,
        readAt,
        createdAt: Number(deliveredAt),
        stage: 'SERVICE_MONITOR' as const,
        level: event.level,
        status: event.status,
        taskId: null,
        projectId: monitorEvent.projectId,
        projectName: monitorEvent.projectName,
        serviceId: monitorEvent.serviceId,
        serviceName: representative ? representative.serviceName : serviceName,
        environmentId: null,
        environmentName: null,
        mailStatus: null,
        monitorEvent,
        ...(affected?.length
          ? {
              hostIncident: {
                status:
                  event.level === 'NORMAL' ? ('RECOVERED' as const) : ('UNREACHABLE' as const),
                serverId: event.serverId,
                serverName: event.serverName,
                handler,
                note,
                task,
                reviewed,
                active: !!activeRoot,
                affectedLocations: affected.map(
                  ({
                    eventId,
                    locationId,
                    monitorId,
                    monitorName,
                    projectId,
                    projectName,
                    serviceId,
                    type,
                  }) => ({
                    eventId,
                    locationId,
                    monitorId,
                    monitorName,
                    projectId,
                    projectName,
                    serviceId,
                    type,
                  }),
                ),
              },
            }
          : {}),
      };
    },
  );
}
