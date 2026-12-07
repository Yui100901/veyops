import type { Migration } from 'kysely';

export const serviceMonitorStateMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('service_monitor_observations')
      .addColumn('location_id', 'text', (c) =>
        c.primaryKey().references('service_log_sources.id').onDelete('cascade'),
      )
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('checked_at', 'bigint')
      .addColumn('message', 'text', (c) => c.notNull())
      .addColumn('instances_json', 'text', (c) => c.notNull())
      .addColumn('config_key', 'text', (c) => c.notNull())
      .addColumn('next_at', 'bigint', (c) => c.notNull())
      .addColumn('lease', 'text')
      .addColumn('lease_until', 'bigint', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('monitor_observations_due')
      .on('service_monitor_observations')
      .columns(['next_at', 'lease_until'])
      .execute();
    await db.schema
      .createTable('service_monitor_events')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('location_id', 'text', (c) =>
        c.notNull().references('service_log_sources.id').onDelete('cascade'),
      )
      .addColumn('kind', 'text', (c) => c.notNull())
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('level', 'text', (c) => c.notNull())
      .addColumn('message', 'text', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('monitor_events_location_time')
      .on('service_monitor_events')
      .columns(['location_id', 'created_at'])
      .execute();
    await db.schema
      .createIndex('monitor_events_time')
      .on('service_monitor_events')
      .columns(['created_at', 'id'])
      .execute();
    await db.schema
      .createTable('service_monitor_notices')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('event_id', 'text', (c) =>
        c.notNull().references('service_monitor_events.id').onDelete('cascade'),
      )
      .addColumn('user_id', 'text', (c) => c.notNull().references('users.id').onDelete('cascade'))
      .addColumn('read_at', 'bigint')
      .addUniqueConstraint('monitor_event_recipient', ['event_id', 'user_id'])
      .execute();
    await db.schema
      .createIndex('monitor_notices_recipient')
      .on('service_monitor_notices')
      .columns(['user_id', 'read_at'])
      .execute();
  },
  async down(db) {
    for (const table of [
      'service_monitor_notices',
      'service_monitor_events',
      'service_monitor_observations',
    ])
      await db.schema.dropTable(table).execute();
  },
};
