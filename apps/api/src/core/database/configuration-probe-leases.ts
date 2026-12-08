import type { Kysely } from 'kysely';
import type { Database } from './schema';

export interface ConfigurationProbeTables {
  configuration_probe_guard: { id: number };
  configuration_probe_hosts: {
    server_id: string;
    lease: string | null;
    lease_until: number;
    identity_key: string;
    result_lease: string | null;
    result_identity: string | null;
    completed_at: number | null;
    sample_json: string | null;
  };
}

export async function migrateConfigurationProbeLeases(db: Kysely<Database>) {
  await db.schema
    .createTable('configuration_probe_guard')
    .addColumn('id', 'integer', (c) => c.primaryKey())
    .execute();
  await db.insertInto('configuration_probe_guard').values({ id: 1 }).execute();
  await db.schema
    .createTable('configuration_probe_hosts')
    .addColumn('server_id', 'text', (c) =>
      c.primaryKey().references('servers.id').onDelete('cascade'),
    )
    .addColumn('lease', 'text')
    .addColumn('lease_until', 'bigint', (c) => c.notNull())
    .addColumn('identity_key', 'text', (c) => c.notNull())
    .addColumn('result_lease', 'text')
    .addColumn('result_identity', 'text')
    .addColumn('completed_at', 'bigint')
    .addColumn('sample_json', 'text')
    .execute();
  await db.schema
    .createIndex('config_probe_active')
    .on('configuration_probe_hosts')
    .column('lease_until')
    .execute();
}

export async function dropConfigurationProbeLeases(db: Kysely<Database>) {
  await db.schema.dropTable('configuration_probe_hosts').execute();
  await db.schema.dropTable('configuration_probe_guard').execute();
}
