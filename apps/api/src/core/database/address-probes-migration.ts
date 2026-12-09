import type { Migration } from 'kysely';
import {
  migrateAddressProbeAlerts,
  dropAddressProbeAlerts,
} from './address-probe-alerts-migration';

export interface AddressProbeTables {
  address_diagnostic_rows: {
    report_id: string;
    address_id: string;
    location: string;
    name: string;
    url: string;
    revision: number;
    created_at: number;
    checked_at: number | null;
    result_json: string | null;
  };
  address_probe_guard: { id: number; next_prune_at: number };
  address_probe_slots: {
    slot: number;
    address_id: string | null;
    server_id: string | null;
    lease: string | null;
    lease_until: number;
  };
  address_probes: {
    address_id: string;
    revision: number;
    enabled: number;
    server_id: string | null;
    interval_seconds: number;
    failure_threshold: number;
    certificate_days: number;
    next_at: number;
    lease: string | null;
    lease_until: number;
    current_json: string | null;
  };
  address_probe_samples: {
    id: string;
    address_id: string;
    revision: number;
    checked_at: number;
    sample_json: string;
  };
}

export const addressProbesMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('address_probe_guard')
      .addColumn('id', 'integer', (c) => c.primaryKey())
      .addColumn('next_prune_at', 'bigint', (c) => c.notNull())
      .execute();
    await db.insertInto('address_probe_guard').values({ id: 1, next_prune_at: 0 }).execute();
    await db.schema
      .createTable('address_probe_slots')
      .addColumn('slot', 'integer', (c) => c.primaryKey())
      .addColumn('address_id', 'text')
      .addColumn('server_id', 'text')
      .addColumn('lease', 'text')
      .addColumn('lease_until', 'bigint', (c) => c.notNull())
      .execute();
    await db
      .insertInto('address_probe_slots')
      .values([1, 2, 3, 4].map((slot) => ({ slot, lease_until: 0 })))
      .execute();
    await db.schema
      .createTable('address_probes')
      .addColumn('address_id', 'text', (c) =>
        c.primaryKey().references('service_addresses.id').onDelete('cascade'),
      )
      .addColumn('revision', 'integer', (c) => c.notNull())
      .addColumn('enabled', 'integer', (c) => c.notNull())
      .addColumn('server_id', 'text', (c) => c.references('servers.id'))
      .addColumn('interval_seconds', 'integer', (c) => c.notNull())
      .addColumn('failure_threshold', 'integer', (c) => c.notNull())
      .addColumn('certificate_days', 'integer', (c) => c.notNull())
      .addColumn('next_at', 'bigint', (c) => c.notNull())
      .addColumn('lease', 'text')
      .addColumn('lease_until', 'bigint', (c) => c.notNull())
      .addColumn('current_json', 'text')
      .execute();
    await db.schema
      .createIndex('address_probe_due')
      .on('address_probes')
      .columns(['enabled', 'next_at', 'address_id'])
      .execute();
    await db.schema
      .createIndex('address_probe_leases')
      .on('address_probes')
      .columns(['lease_until', 'server_id'])
      .execute();
    await db.schema
      .createTable('address_probe_samples')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('address_id', 'text', (c) =>
        c.notNull().references('service_addresses.id').onDelete('cascade'),
      )
      .addColumn('revision', 'integer', (c) => c.notNull())
      .addColumn('checked_at', 'bigint', (c) => c.notNull())
      .addColumn('sample_json', 'text', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('address_probe_history')
      .on('address_probe_samples')
      .columns(['address_id', 'checked_at', 'id'])
      .execute();
    await db.schema
      .createIndex('address_probe_expiry')
      .on('address_probe_samples')
      .columns(['checked_at', 'id'])
      .execute();
    await migrateAddressProbeAlerts(db);
  },
  async down(db) {
    await dropAddressProbeAlerts(db);
    await db.schema.dropTable('address_probe_samples').execute();
    await db.schema.dropTable('address_probes').execute();
    await db.schema.dropTable('address_probe_slots').execute();
    await db.schema.dropTable('address_probe_guard').execute();
  },
};
