import type { Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import { monitorLocations } from './monitor-activity';

// Location events cascade on monitor deletion. A host incident may still span other monitors.
export async function preserveHostIncidents(
  tx: Transaction<Database>,
  monitorId: string,
  postgres: boolean,
) {
  const locations = tx
    .selectFrom('service_log_sources')
    .where('monitor_id', '=', monitorId)
    .select('id');
  if (postgres) await locations.orderBy('id').forUpdate().execute();
  const roots = await tx
    .selectFrom('service_monitor_events as e')
    .innerJoin('service_log_sources as l', 'l.id', 'e.location_id')
    .select(['e.id', 'e.created_at', 'l.server_id'])
    .where('l.monitor_id', '=', monitorId)
    .whereRef('e.host_event_id', '=', 'e.id')
    .orderBy('l.server_id')
    .orderBy('e.id')
    .execute();
  if (!roots.length) return;
  // Collectors lock one location, then its host outage. Lock in the same order,
  // including possible recovery-event destinations before acquiring any outage lock.
  // SQLite already owns the write lock from lockProjectGraph in the caller.
  if (postgres) {
    const hosts = [...new Set(roots.map((root) => root.server_id))];
    await tx
      .selectFrom('service_log_sources')
      .select('id')
      .where('server_id', 'in', hosts)
      .where('monitor_id', '!=', monitorId)
      .orderBy('id')
      .forUpdate()
      .execute();
    await tx
      .selectFrom('service_monitor_host_outages')
      .select('server_id')
      .where('server_id', 'in', hosts)
      .orderBy('server_id')
      .forUpdate()
      .execute();
  }
  for (const root of roots) {
    const successor = await monitorLocations(tx)
      .innerJoin('service_monitor_events as member', 'member.location_id', 'l.id')
      .select(['member.id', 'member.location_id'])
      .where('member.host_event_id', '=', root.id)
      .where('member.kind', '=', 'UNREACHABLE')
      .where('l.server_id', '=', root.server_id)
      .where('l.monitor_id', '!=', monitorId)
      .where('l.removed_at', 'is', null)
      .orderBy('member.created_at')
      .orderBy('member.id')
      .executeTakeFirst();
    if (!successor) continue;
    const migrated = await tx
      .updateTable('incident_cases')
      .set({ anchor_id: successor.id })
      .where('anchor_id', '=', root.id)
      .returning('id')
      .executeTakeFirst();
    if (migrated) {
      const survivor = await tx
        .selectFrom('service_log_sources')
        .select(['monitor_id', 'project_id'])
        .where('id', '=', successor.location_id)
        .executeTakeFirstOrThrow();
      await tx
        .updateTable('operations_notices')
        .set({
          project_id: survivor.project_id,
          href:
            '#/service-management/' +
            survivor.monitor_id +
            '?' +
            new URLSearchParams({ locationId: successor.location_id, eventId: successor.id }),
        })
        .where('event_key', 'like', migrated.id + '/%')
        .execute();
    }
    await tx
      .updateTable('service_monitor_notices')
      .set((eb) => ({
        event_id: successor.id,
        delivered_at: eb.fn.coalesce('delivered_at', eb.val(root.created_at)),
      }))
      .where('event_id', '=', root.id)
      .execute();
    await tx
      .updateTable('service_monitor_host_outages')
      .set({ event_id: successor.id })
      .where('server_id', '=', root.server_id)
      .where('event_id', '=', root.id)
      .execute();
    // A group recovery formerly anchored at the deleted monitor belongs to the host.
    // Preserve its receipt and timestamp without adding a false raw recovery at the surviving location.
    await tx
      .updateTable('service_monitor_events')
      .set({ kind: 'HOST_RECOVERED', location_id: successor.location_id, instances_json: '[]' })
      .where('host_event_id', '=', root.id)
      .where('location_id', 'in', locations)
      .where('kind', 'in', ['RECOVERED', 'HOST_RECOVERED'])
      .execute();
    await tx
      .updateTable('service_monitor_events')
      .set({ host_event_id: successor.id })
      .where('host_event_id', '=', root.id)
      .execute();
  }
}
