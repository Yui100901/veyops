import type { Migration } from 'kysely';

export const serviceLogsMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('service_log_sources')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('project_id', 'text', (c) =>
        c.notNull().references('projects.id').onDelete('cascade'),
      )
      .addColumn('service_id', 'text', (c) =>
        c.notNull().references('services.id').onDelete('cascade'),
      )
      .addColumn('server_id', 'text', (c) =>
        c.notNull().references('servers.id').onDelete('cascade'),
      )
      .addColumn('type', 'text', (c) => c.notNull())
      .addColumn('enabled', 'integer', (c) => c.notNull())
      .addColumn('read_from', 'bigint', (c) => c.notNull())
      .addColumn('next_at', 'bigint', (c) => c.notNull())
      .addColumn('lease', 'text')
      .addColumn('lease_until', 'bigint', (c) => c.notNull())
      .addColumn('attempted_at', 'bigint')
      .addColumn('succeeded_at', 'bigint')
      .addColumn('error', 'text')
      .addUniqueConstraint('service_log_source_resource', ['service_id', 'server_id', 'type'])
      .execute();
    await db.schema
      .createIndex('service_log_due')
      .on('service_log_sources')
      .columns(['enabled', 'next_at'])
      .execute();
    await db.schema
      .createTable('service_log_streams')
      .addColumn('source_id', 'text', (c) =>
        c.notNull().references('service_log_sources.id').onDelete('cascade'),
      )
      .addColumn('instance_id', 'text', (c) => c.notNull())
      .addColumn('cursor', 'text', (c) => c.notNull())
      .addColumn('updated_at', 'bigint', (c) => c.notNull())
      .addPrimaryKeyConstraint('service_log_stream_key', ['source_id', 'instance_id'])
      .execute();
    await db.schema
      .createTable('service_log_entries')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('source_id', 'text', (c) =>
        c.notNull().references('service_log_sources.id').onDelete('cascade'),
      )
      .addColumn('instance_id', 'text', (c) => c.notNull())
      .addColumn('instance_name', 'text', (c) => c.notNull())
      .addColumn('at', 'bigint', (c) => c.notNull())
      .addColumn('stream', 'text', (c) => c.notNull())
      .addColumn('message', 'text', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('service_log_entries_source_time')
      .on('service_log_entries')
      .columns(['source_id', 'at', 'id'])
      .execute();
    await db.schema
      .createIndex('service_log_entries_time')
      .on('service_log_entries')
      .column('at')
      .execute();
  },
  async down(db) {
    for (const table of ['service_log_entries', 'service_log_streams', 'service_log_sources'])
      await db.schema.dropTable(table).execute();
  },
};
