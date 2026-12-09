import type { Migration } from 'kysely';

interface VersionScope {
  service_id: string;
  environment_id: string;
}

export interface VersionChecksSchema {
  service_version_reports: VersionScope & {
    id: string;
    created_at: number;
    finished_at: number;
    counts_json: string;
    targets_json: string;
  };
  service_version_observations: VersionScope & {
    server_id: string;
    scope_key: string;
    actual: string;
    checked_at: number;
  };
}

export const versionChecksMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('service_version_reports')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('service_id', 'text', (c) =>
        c.notNull().references('services.id').onDelete('cascade'),
      )
      .addColumn('environment_id', 'text', (c) =>
        c.notNull().references('environments.id').onDelete('cascade'),
      )
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('finished_at', 'bigint', (c) => c.notNull())
      .addColumn('counts_json', 'text', (c) => c.notNull())
      .addColumn('targets_json', 'text', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('service_version_report_history')
      .on('service_version_reports')
      .columns(['service_id', 'environment_id', 'created_at', 'id'])
      .execute();
    await db.schema
      .createTable('service_version_observations')
      .addColumn('service_id', 'text', (c) =>
        c.notNull().references('services.id').onDelete('cascade'),
      )
      .addColumn('environment_id', 'text', (c) =>
        c.notNull().references('environments.id').onDelete('cascade'),
      )
      .addColumn('server_id', 'text', (c) => c.notNull())
      .addColumn('scope_key', 'text', (c) => c.notNull())
      .addColumn('actual', 'text', (c) => c.notNull())
      .addColumn('checked_at', 'bigint', (c) => c.notNull())
      .addPrimaryKeyConstraint('service_version_observation_key', [
        'service_id',
        'environment_id',
        'server_id',
        'scope_key',
      ])
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('service_version_observations').execute();
    await db.schema.dropTable('service_version_reports').execute();
  },
};
