import type { Migration } from 'kysely';
import {
  migrateConfigurationProbeLeases,
  dropConfigurationProbeLeases,
} from './configuration-probe-leases';

export interface ConfigurationInspectionsSchema {
  configuration_baselines: {
    group_id: string;
    version: number;
    current_version: number;
    baseline_json: string;
    interval_minutes: number | null;
    next_at: number | null;
  };
  configuration_inspections: {
    id: string;
    group_id: string | null;
    created_at: number;
    summary_json: string;
    report_json: string;
  };
  configuration_schedule_guard: { id: number; owner: string | null; expires_at: number };
  configuration_host_readings: {
    scope_id: string;
    server_id: string;
    field: string;
    sampled_at: number;
    value: string;
  };
  configuration_field_comparisons: {
    scope_id: string;
    server_id: string;
    reference_key: string;
    field: string;
    sampled_at: number;
    matches: number;
  };
}

export const configurationInspectionsMigration: Migration = {
  async up(db) {
    await migrateConfigurationProbeLeases(db);
    await db.schema
      .createTable('configuration_schedule_guard')
      .addColumn('id', 'integer', (c) => c.primaryKey())
      .addColumn('owner', 'text')
      .addColumn('expires_at', 'bigint', (c) => c.notNull())
      .execute();
    await db
      .insertInto('configuration_schedule_guard')
      .values({ id: 1, owner: null, expires_at: 0 })
      .execute();
    await db.schema
      .createTable('configuration_baselines')
      .addColumn('group_id', 'text', (c) =>
        c.notNull().references('server_groups.id').onDelete('cascade'),
      )
      .addColumn('version', 'integer', (c) => c.notNull())
      .addColumn('current_version', 'integer', (c) => c.notNull())
      .addColumn('baseline_json', 'text', (c) => c.notNull())
      .addColumn('interval_minutes', 'integer')
      .addColumn('next_at', 'bigint')
      .addPrimaryKeyConstraint('configuration_baseline_versions', ['group_id', 'version'])
      .execute();
    await db.schema
      .createIndex('configuration_baselines_due')
      .on('configuration_baselines')
      .columns(['current_version', 'next_at'])
      .execute();
    // Immutable inspection snapshots continue to identify old groups and hosts after their removal.
    await db.schema
      .createTable('configuration_inspections')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('group_id', 'text')
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('summary_json', 'text', (c) => c.notNull())
      .addColumn('report_json', 'text', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('configuration_inspections_time')
      .on('configuration_inspections')
      .columns(['created_at', 'id'])
      .execute();
    await db.schema
      .createIndex('configuration_inspections_group_time')
      .on('configuration_inspections')
      .columns(['group_id', 'created_at', 'id'])
      .execute();
    await db.schema
      .createTable('configuration_host_readings')
      .addColumn('scope_id', 'text', (c) => c.notNull())
      .addColumn('server_id', 'text', (c) => c.notNull())
      .addColumn('field', 'text', (c) => c.notNull())
      .addColumn('sampled_at', 'bigint', (c) => c.notNull())
      .addColumn('value', 'text', (c) => c.notNull())
      .addPrimaryKeyConstraint('configuration_host_reading', [
        'scope_id',
        'server_id',
        'field',
        'sampled_at',
      ])
      .execute();
    await db.schema
      .createIndex('configuration_host_reading_time')
      .on('configuration_host_readings')
      .columns(['server_id', 'field', 'sampled_at'])
      .execute();
    await db.schema
      .createTable('configuration_field_comparisons')
      .addColumn('scope_id', 'text', (c) => c.notNull())
      .addColumn('server_id', 'text', (c) => c.notNull())
      .addColumn('reference_key', 'text', (c) => c.notNull())
      .addColumn('field', 'text', (c) => c.notNull())
      .addColumn('sampled_at', 'bigint', (c) => c.notNull())
      .addColumn('matches', 'integer', (c) => c.notNull())
      .addPrimaryKeyConstraint('configuration_field_comparison', [
        'scope_id',
        'server_id',
        'reference_key',
        'field',
        'sampled_at',
      ])
      .execute();
    await db.schema
      .createIndex('configuration_comparison_first_last')
      .on('configuration_field_comparisons')
      .columns(['scope_id', 'server_id', 'reference_key', 'field', 'matches', 'sampled_at'])
      .execute();
  },
  async down(db) {
    await dropConfigurationProbeLeases(db);
    await db.schema.dropTable('configuration_field_comparisons').execute();
    await db.schema.dropTable('configuration_host_readings').execute();
    await db.schema.dropTable('configuration_schedule_guard').execute();
    await db.schema.dropTable('configuration_inspections').execute();
    await db.schema.dropTable('configuration_baselines').execute();
  },
};
