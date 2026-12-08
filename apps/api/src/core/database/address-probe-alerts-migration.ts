import type { Kysely } from 'kysely';
import type { NotificationLevel } from '../../modules/notifications/notification.types';

export type AddressProbeAlertKind = 'FAILURE' | 'RECOVERY' | 'CERTIFICATE_EXPIRING';

export interface AddressProbeAlertsSchema {
  address_probe_alert_state: {
    address_id: string;
    revision: number;
    checked_at: number | null;
    failures: number;
    first_failure_at: number | null;
    notified_failure_at: number | null;
    notified_cert_expiry: number | null;
  };
  address_probe_alert_events: {
    id: string;
    address_id: string;
    revision: number;
    kind: AddressProbeAlertKind;
    level: NotificationLevel;
    checked_at: number;
    address_name: string;
    location_name: string;
    http_status: number | null;
    failure_kind: string | null;
    first_failure_at: number | null;
    certificate_expires_at: number | null;
  };
  address_probe_alert_receipts: {
    id: string;
    event_id: string;
    user_id: string;
    read_at: number | null;
    created_at: number;
  };
}

export async function migrateAddressProbeAlerts<DB>(db: Kysely<DB>) {
  await db.schema
    .createTable('address_probe_alert_state')
    .addColumn('address_id', 'text', (c) =>
      c.primaryKey().references('service_addresses.id').onDelete('cascade'),
    )
    .addColumn('revision', 'integer', (c) => c.notNull())
    .addColumn('checked_at', 'bigint')
    .addColumn('failures', 'integer', (c) => c.notNull())
    .addColumn('first_failure_at', 'bigint')
    .addColumn('notified_failure_at', 'bigint')
    .addColumn('notified_cert_expiry', 'bigint')
    .execute();
  await db.schema
    .createTable('address_probe_alert_events')
    .addColumn('id', 'text', (c) => c.primaryKey())
    .addColumn('address_id', 'text', (c) =>
      c.notNull().references('service_addresses.id').onDelete('cascade'),
    )
    .addColumn('revision', 'integer', (c) => c.notNull())
    .addColumn('kind', 'text', (c) => c.notNull())
    .addColumn('level', 'text', (c) => c.notNull())
    .addColumn('checked_at', 'bigint', (c) => c.notNull())
    .addColumn('address_name', 'text', (c) => c.notNull())
    .addColumn('location_name', 'text', (c) => c.notNull())
    .addColumn('http_status', 'integer')
    .addColumn('failure_kind', 'text')
    .addColumn('first_failure_at', 'bigint')
    .addColumn('certificate_expires_at', 'bigint')
    .addUniqueConstraint('address_probe_transition_once', [
      'address_id',
      'revision',
      'checked_at',
      'kind',
    ])
    .execute();
  await db.schema
    .createTable('address_probe_alert_receipts')
    .addColumn('id', 'text', (c) => c.primaryKey())
    .addColumn('event_id', 'text', (c) =>
      c.notNull().references('address_probe_alert_events.id').onDelete('cascade'),
    )
    .addColumn('user_id', 'text', (c) => c.notNull().references('users.id').onDelete('cascade'))
    .addColumn('read_at', 'bigint')
    .addColumn('created_at', 'bigint', (c) => c.notNull())
    .addUniqueConstraint('address_probe_receipt_once', ['event_id', 'user_id'])
    .execute();
  await db.schema
    .createIndex('address_probe_recipient_unread')
    .on('address_probe_alert_receipts')
    .columns(['user_id', 'read_at'])
    .execute();
  await db.schema
    .createIndex('address_probe_recipient_time')
    .on('address_probe_alert_receipts')
    .columns(['user_id', 'created_at', 'id'])
    .execute();
}

export async function dropAddressProbeAlerts<DB>(db: Kysely<DB>) {
  await db.schema.dropTable('address_probe_alert_receipts').execute();
  await db.schema.dropTable('address_probe_alert_events').execute();
  await db.schema.dropTable('address_probe_alert_state').execute();
}
