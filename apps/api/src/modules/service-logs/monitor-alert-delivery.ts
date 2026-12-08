import { randomUUID } from 'node:crypto';
import type { Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import { activeMaintenance } from './maintenance-windows';
import { monitorLocations } from './monitor-activity';
import type { MonitorEventKind, MonitorStatus } from './runtime-observation';

type Tx = Transaction<Database>;
type AlertEvent = { id: string; kind: MonitorEventKind };
type Sample = {
  locationId: string;
  serverId: string;
  previous: MonitorStatus;
  status: MonitorStatus;
  checkedAt: number;
  enabled: boolean;
};

async function deliver(tx: Tx, eventId: string) {
  const users = await tx
    .selectFrom('users')
    .select('id')
    .where('status', '=', 'ACTIVE')
    .where('role', 'in', ['ADMIN', 'OPERATOR', 'VIEWER'])
    .execute();
  const deliveredAt = Date.now();
  for (let i = 0; i < users.length; i += 100) {
    await tx
      .insertInto('service_monitor_notices')
      .values(
        users.slice(i, i + 100).map((user) => ({
          id: randomUUID(),
          user_id: user.id,
          event_id: eventId,
          read_at: null,
          delivered_at: deliveredAt,
        })),
      )
      .onConflict((c) => c.columns(['event_id', 'user_id']).doNothing())
      .execute();
  }
}

function unreachableMembers(tx: Tx, root: string, server: string) {
  return monitorLocations(tx)
    .innerJoin('service_monitor_events as member', 'member.location_id', 'l.id')
    .innerJoin('service_monitor_observations as o', 'o.location_id', 'l.id')
    .where('member.host_event_id', '=', root)
    .where('member.kind', '=', 'UNREACHABLE')
    .where('member.host_recovered_at', 'is', null)
    .where('l.server_id', '=', server)
    .where('l.monitor_enabled', '=', 1)
    .where('l.alerts_enabled', '=', 1)
    .where('l.removed_at', 'is', null)
    .where('o.status', 'in', ['PENDING', 'UNREACHABLE', 'UNKNOWN'])
    .select('l.id');
}

async function linkEvent(tx: Tx, eventId: string, root: string) {
  await tx
    .updateTable('service_monitor_events')
    .set({ host_event_id: root })
    .where('id', '=', eventId)
    .execute();
}

async function hostFailure(tx: Tx, sample: Sample, eventId: string) {
  // The upsert locks this specific host until both the membership and receipt commit.
  const outage = await tx
    .insertInto('service_monitor_host_outages')
    .values({ server_id: sample.serverId, event_id: eventId })
    .onConflict((c) =>
      c.column('server_id').doUpdateSet((eb) => ({
        event_id: eb.ref('service_monitor_host_outages.event_id'),
      })),
    )
    .returning('event_id')
    .executeTakeFirstOrThrow();
  let root = outage.event_id;
  // A previous member may have been disabled, moved or archived without a recovery sample.
  if (
    root !== eventId &&
    !(await unreachableMembers(tx, root, sample.serverId).executeTakeFirst())
  ) {
    await tx
      .updateTable('service_monitor_host_outages')
      .set({ event_id: eventId })
      .where('server_id', '=', sample.serverId)
      .execute();
    root = eventId;
  }
  await linkEvent(tx, eventId, root);
  if (root === eventId) await deliver(tx, eventId);
}

async function finishHostOutage(tx: Tx, sample: Sample, notify: boolean, recovery?: AlertEvent) {
  const outage = await tx
    .updateTable('service_monitor_host_outages')
    .set((eb) => ({ event_id: eb.ref('event_id') }))
    .where('server_id', '=', sample.serverId)
    .returning('event_id')
    .executeTakeFirst();
  if (!outage) return false;
  const member = await tx
    .updateTable('service_monitor_events')
    .set({ host_recovered_at: sample.checkedAt })
    .where('host_event_id', '=', outage.event_id)
    .where('location_id', '=', sample.locationId)
    .where('kind', '=', 'UNREACHABLE')
    .where('host_recovered_at', 'is', null)
    .returning('id')
    .executeTakeFirst();
  if (!member) return false;
  if (await unreachableMembers(tx, outage.event_id, sample.serverId).executeTakeFirst())
    return true;
  await tx
    .deleteFrom('service_monitor_host_outages')
    .where('server_id', '=', sample.serverId)
    .execute();
  if (notify) {
    if (recovery) {
      await linkEvent(tx, recovery.id, outage.event_id);
      await deliver(tx, recovery.id);
    } else {
      // SSH can recover while this service is still stopped or failing. Preserve
      // both facts, with the host-only event excluded from the service timeline.
      const eventId = randomUUID();
      await tx
        .insertInto('service_monitor_events')
        .values({
          id: eventId,
          location_id: sample.locationId,
          host_event_id: outage.event_id,
          kind: 'HOST_RECOVERED',
          instances_json: '[]',
          status: 'RUNNING',
          level: 'NORMAL',
          message: '服务器 SSH 连接已恢复',
          created_at: sample.checkedAt,
        })
        .execute();
      await deliver(tx, eventId);
    }
  }
  return true;
}

export async function deliverMonitorSample(tx: Tx, sample: Sample, changes: AlertEvent[]) {
  const events = changes.filter((event) => event.kind !== 'RUNNING');
  // Re-enabling a location resets its observation to PENDING while its outage membership survives.
  const confirmReachable =
    ['PENDING', 'UNREACHABLE', 'UNKNOWN'].includes(sample.previous) &&
    !['PENDING', 'UNREACHABLE', 'UNKNOWN'].includes(sample.status);
  if (!events.length && !confirmReachable && ['RUNNING', 'PENDING'].includes(sample.status)) return;

  const deferred = await tx
    .selectFrom('service_monitor_deferred as d')
    .innerJoin('service_monitor_events as e', 'e.id', 'd.event_id')
    .select(['e.id', 'e.kind', 'e.status'])
    .where('d.location_id', '=', sample.locationId)
    .executeTakeFirst();
  if (!events.length && !deferred && !confirmReachable) return;
  const muted = sample.enabled && (await activeMaintenance(tx, sample.serverId, sample.checkedAt));
  const recoveredMember =
    confirmReachable &&
    (await finishHostOutage(
      tx,
      sample,
      sample.enabled && !muted,
      events.find((e) => e.kind === 'RECOVERED'),
    ));
  if (muted && sample.status !== 'RUNNING') {
    const failure =
      events.find((e) => e.kind === sample.status) ?? events.find((e) => e.kind !== 'RECOVERED');
    if (failure) {
      await tx
        .insertInto('service_monitor_deferred')
        .values({ location_id: sample.locationId, event_id: failure.id })
        .onConflict((c) => c.column('location_id').doUpdateSet({ event_id: failure.id }))
        .execute();
    }
    return;
  }
  if (deferred) {
    await tx
      .deleteFrom('service_monitor_deferred')
      .where('location_id', '=', sample.locationId)
      .execute();
  }
  if (!sample.enabled || muted) return;

  if (
    deferred &&
    deferred.status === sample.status &&
    !events.some((e) => e.kind === deferred.kind)
  )
    events.unshift(deferred);
  for (const event of events) {
    if (
      event.kind === 'RECOVERED' &&
      (recoveredMember || sample.previous === 'UNREACHABLE' || deferred)
    )
      continue;
    if (event.kind === 'UNREACHABLE') await hostFailure(tx, sample, event.id);
    else await deliver(tx, event.id);
  }
}
