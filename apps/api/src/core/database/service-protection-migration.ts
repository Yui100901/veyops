import type { Migration } from 'kysely';

export interface ProtectionSchema {
  service_protection_configs: {
    service_id: string;
    project_id: string;
    owner_id: string;
    revision: number;
    config_json: string;
    next_at: number | null;
    cleanup_at: number;
    updated_at: number;
  };
  service_protection_jobs: {
    task_id: string;
    service_id: string;
    kind: string;
    copy_id: string | null;
    snapshot_json: string;
    created_at: number;
    error_code: string | null;
    verified_database: string | null;
    validation_server_id: string | null;
    verified_at: number | null;
  };
  service_protection_copies: {
    id: string;
    service_id: string;
    task_id: string;
    created_at: number;
    source_server_id: string;
    source_database: string;
    storage_server_id: string;
    physical_json: string;
    vault_json: string;
    pinned: number;
    status: string;
    last_verified_at: number | null;
    delete_task_id: string | null;
  };
}

export const serviceProtectionMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('service_protection_configs')
      .addColumn('service_id', 'text', (c) => c.primaryKey().references('services.id'))
      .addColumn('project_id', 'text', (c) => c.notNull().references('projects.id'))
      .addColumn('owner_id', 'text', (c) => c.notNull().references('users.id'))
      .addColumn('revision', 'integer', (c) => c.notNull())
      .addColumn('config_json', 'text', (c) => c.notNull())
      .addColumn('next_at', 'bigint')
      .addColumn('cleanup_at', 'bigint', (c) => c.notNull())
      .addColumn('updated_at', 'bigint', (c) => c.notNull())
      .execute();
    for (const col of ['next_at', 'cleanup_at'])
      await db.schema
        .createIndex('protection_config_' + col)
        .on('service_protection_configs')
        .columns([col, 'service_id'])
        .execute();
    await db.schema
      .createTable('service_protection_jobs')
      .addColumn('task_id', 'text', (c) => c.primaryKey().references('tasks.id'))
      .addColumn('service_id', 'text', (c) => c.notNull().references('services.id'))
      .addColumn('kind', 'text', (c) => c.notNull())
      .addColumn('copy_id', 'text')
      .addColumn('snapshot_json', 'text', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('error_code', 'text')
      .addColumn('verified_database', 'text')
      .addColumn('validation_server_id', 'text')
      .addColumn('verified_at', 'bigint')
      .execute();
    await db.schema
      .createIndex('protection_jobs_service')
      .on('service_protection_jobs')
      .columns(['service_id', 'created_at', 'task_id'])
      .execute();
    await db.schema
      .createIndex('protection_jobs_copy')
      .on('service_protection_jobs')
      .columns(['copy_id', 'kind'])
      .execute();
    await db.schema
      .createTable('service_protection_copies')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('service_id', 'text', (c) => c.notNull().references('services.id'))
      .addColumn('task_id', 'text', (c) => c.unique().notNull().references('tasks.id'))
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('source_server_id', 'text', (c) => c.notNull())
      .addColumn('source_database', 'text', (c) => c.notNull())
      .addColumn('storage_server_id', 'text', (c) => c.notNull())
      .addColumn('physical_json', 'text', (c) => c.notNull())
      .addColumn('vault_json', 'text', (c) => c.notNull())
      .addColumn('pinned', 'integer', (c) => c.notNull())
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('last_verified_at', 'bigint')
      .addColumn('delete_task_id', 'text')
      .execute();
    await db.schema
      .createIndex('protection_copy_history')
      .on('service_protection_copies')
      .columns(['service_id', 'created_at', 'id'])
      .execute();
    await db.schema
      .createIndex('protection_copy_retention')
      .on('service_protection_copies')
      .columns(['service_id', 'status', 'pinned', 'created_at'])
      .execute();
  },
  async down(db) {
    for (const t of [
      'service_protection_copies',
      'service_protection_jobs',
      'service_protection_configs',
    ])
      await db.schema.dropTable(t).execute();
  },
};
