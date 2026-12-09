import { randomUUID } from 'node:crypto';
import type { Kysely, Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { AddressProbeAlertKind } from '../../core/database/address-probe-alerts-migration';
import { activeMaintenance } from '../service-logs/maintenance-windows';
import type { NotificationsQuery } from './notification.types';

interface AlertSample {
  addressId: string;
  revision: number;
  projectId: string;
  serviceId: string;
  addressName: string;
  locationServerId: string | null;
  locationName: string;
  checkedAt: number;
  outcome: 'HEALTHY' | 'FAILED' | 'UNKNOWN';
  failureThreshold: number;
  certificateWarningDays: number;
  certificateExpiresAt: number | null;
  httpStatus: number | null;
  failureKind?: string | null;
}

const fresh = {
  checked_at: null,
  failures: 0,
  first_failure_at: null,
  notified_failure_at: null,
  notified_cert_expiry: null,
};
const alertLevels = {
  FAILURE: 'FAILURE',
  RECOVERY: 'NORMAL',
  CERTIFICATE_EXPIRING: 'WARNING',
} as const;

async function deliver(
  tx: Transaction<Database>,
  sample: AlertSample,
  kind: AddressProbeAlertKind,
  firstFailureAt: number | null,
) {
  const id = randomUUID();
  await tx
    .insertInto('address_probe_alert_events')
    .values({
      id,
      address_id: sample.addressId,
      revision: sample.revision,
      kind,
      level: alertLevels[kind],
      checked_at: sample.checkedAt,
      address_name: sample.addressName,
      location_name: sample.locationName,
      http_status: sample.httpStatus,
      first_failure_at: firstFailureAt,
      certificate_expires_at: sample.certificateExpiresAt,
      failure_kind: sample.failureKind ?? null,
    })
    .execute();
  const users = await tx
    .selectFrom('users')
    .select('id')
    .where('status', '=', 'ACTIVE')
    .where('role', 'in', ['ADMIN', 'OPERATOR', 'VIEWER'])
    .execute();
  for (let offset = 0; offset < users.length; offset += 100) {
    await tx
      .insertInto('address_probe_alert_receipts')
      .values(
        users.slice(offset, offset + 100).map((user) => ({
          id: randomUUID(),
          event_id: id,
          user_id: user.id,
          created_at: sample.checkedAt,
          read_at: null,
        })),
      )
      .execute();
  }
}

// Called in the transaction that accepted this revision and completed its sampling lease.
export async function recordAddressProbeAlerts(tx: Transaction<Database>, sample: AlertSample) {
  const stored = await tx
    .insertInto('address_probe_alert_state')
    .values({
      ...fresh,
      address_id: sample.addressId,
      revision: sample.revision,
    })
    .onConflict((c) =>
      c
        .column('address_id')
        .doUpdateSet((eb) => ({ address_id: eb.ref('address_probe_alert_state.address_id') })),
    )
    .returningAll()
    .executeTakeFirstOrThrow();
  if (
    stored.revision > sample.revision ||
    (stored.revision === sample.revision &&
      stored.checked_at !== null &&
      stored.checked_at >= sample.checkedAt)
  )
    return;
  const state = stored.revision === sample.revision ? stored : fresh;
  const failures =
    sample.outcome === 'FAILED' ? Math.min(state.failures + 1, sample.failureThreshold) : 0;
  const firstFailure = failures ? (state.first_failure_at ?? sample.checkedAt) : null;
  let notifiedFailure = state.notified_failure_at;
  let notifiedExpiry = state.notified_cert_expiry;
  const expiry = sample.certificateExpiresAt;
  const certificateDue =
    sample.outcome !== 'UNKNOWN' &&
    expiry !== null &&
    expiry > sample.checkedAt &&
    expiry - sample.checkedAt <= sample.certificateWarningDays * 86_400_000 &&
    expiry !== notifiedExpiry;
  const failed =
    firstFailure !== null && failures >= sample.failureThreshold && notifiedFailure === null;
  const recovered = sample.outcome === 'HEALTHY' && notifiedFailure !== null;
  // Check mute status only for transitions that would produce a receipt. Unknown samples
  // break a failure streak but cannot recover an already announced outage.
  if (
    (failed || recovered || certificateDue) &&
    !(
      sample.locationServerId &&
      (await activeMaintenance(tx, sample.locationServerId, sample.checkedAt))
    )
  ) {
    if (failed) {
      await deliver(tx, sample, 'FAILURE', firstFailure);
      notifiedFailure = firstFailure;
    } else if (recovered) {
      await deliver(tx, sample, 'RECOVERY', notifiedFailure);
      notifiedFailure = null;
    }
    if (certificateDue) {
      await deliver(tx, sample, 'CERTIFICATE_EXPIRING', null);
      notifiedExpiry = expiry;
    }
  }
  await tx
    .updateTable('address_probe_alert_state')
    .set({
      revision: sample.revision,
      checked_at: sample.checkedAt,
      failures,
      first_failure_at: firstFailure,
      notified_failure_at: notifiedFailure,
      notified_cert_expiry: notifiedExpiry,
    })
    .where('address_id', '=', sample.addressId)
    .execute();
}

export function addressProbeInbox(db: Kysely<Database>, userId: string) {
  return db
    .selectFrom('address_probe_alert_receipts as n')
    .innerJoin('address_probe_alert_events as e', 'e.id', 'n.event_id')
    .innerJoin('service_addresses as a', 'a.id', 'e.address_id')
    .innerJoin('services as s', 's.id', 'a.service_id')
    .innerJoin('projects as p', 'p.id', 's.project_id')
    .where('n.user_id', '=', userId)
    .where('p.deleted_at', 'is', null)
    .where('s.archived_at', 'is', null);
}

export async function addressProbeNotices(
  db: Kysely<Database>,
  userId: string,
  filters: NotificationsQuery,
) {
  let query = addressProbeInbox(db, userId).select([
    'n.id',
    'n.read_at as readAt',
    'n.created_at as createdAt',
    'p.id as projectId',
    'p.name as projectName',
    's.id as serviceId',
    's.name as serviceName',
    'e.level',
    'e.kind',
    'e.address_id as addressId',
    'e.address_name as addressName',
    'e.location_name as locationName',
    'e.revision',
    'e.checked_at as checkedAt',
    'e.first_failure_at as firstFailureAt',
    'e.http_status as httpStatus',
    'e.failure_kind as failureKind',
    'e.certificate_expires_at as certificateExpiresAt',
  ]);
  if (filters.projectId) query = query.where('p.id', '=', filters.projectId);
  if (filters.level) query = query.where('e.level', '=', filters.level);
  if (filters.unread !== undefined)
    query = query.where('n.read_at', filters.unread === 'true' ? 'is' : 'is not', null);
  const rows = await query
    .orderBy('n.created_at', 'desc')
    .orderBy('n.id', 'desc')
    .limit(200)
    .execute();
  return rows.map(
    ({
      id,
      readAt,
      createdAt,
      projectId,
      projectName,
      serviceId,
      serviceName,
      level,
      ...addressProbe
    }) => ({
      id,
      readAt,
      createdAt,
      projectId,
      projectName,
      serviceId,
      serviceName,
      level,
      stage: 'ADDRESS_PROBE' as const,
      status: addressProbe.kind,
      taskId: null,
      environmentId: null,
      environmentName: null,
      mailStatus: null,
      addressProbe,
    }),
  );
}
