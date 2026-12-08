import { sql, type Migration } from 'kysely';

export const monitorMaintenanceMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('maintenance_windows')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('scope_type', 'text', (c) => c.notNull())
      .addColumn('scope_id', 'text', (c) => c.notNull())
      .addColumn('scope_name', 'text', (c) => c.notNull())
      .addColumn('reason', 'text', (c) => c.notNull())
      .addColumn('starts_at', 'bigint', (c) => c.notNull())
      .addColumn('ends_at', 'bigint', (c) => c.notNull())
      .addColumn('ended_at', 'bigint')
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addCheckConstraint('maintenance_time_range', sql`ends_at > starts_at`)
      .execute();
    await db.schema
      .createIndex('maintenance_windows_end')
      .on('maintenance_windows')
      .columns(['ended_at', 'ends_at'])
      .execute();
    await db.schema
      .createTable('maintenance_window_servers')
      .addColumn('window_id', 'text', (c) =>
        c.notNull().references('maintenance_windows.id').onDelete('cascade'),
      )
      // Snapshot host identity and name, even after a group or server is removed.
      .addColumn('server_id', 'text', (c) => c.notNull())
      .addColumn('server_name', 'text', (c) => c.notNull())
      .addPrimaryKeyConstraint('maintenance_window_server', ['window_id', 'server_id'])
      .execute();
    await db.schema
      .createIndex('maintenance_server_windows')
      .on('maintenance_window_servers')
      .columns(['server_id', 'window_id'])
      .execute();
    await db.schema
      .alterTable('service_monitor_events')
      .addColumn('host_event_id', 'text')
      .execute();
    await db.schema
      .alterTable('service_monitor_events')
      .addColumn('host_recovered_at', 'bigint')
      .execute();
    await db.schema
      .createIndex('monitor_events_outage_locations')
      .on('service_monitor_events')
      .columns(['host_event_id', 'location_id'])
      .execute();
    await db.schema
      .createTable('service_monitor_host_outages')
      .addColumn('server_id', 'text', (c) =>
        c.primaryKey().references('servers.id').onDelete('cascade'),
      )
      .addColumn('event_id', 'text', (c) =>
        c.notNull().references('service_monitor_events.id').onDelete('cascade'),
      )
      .execute();
    await db.schema
      .alterTable('service_monitor_notices')
      .addColumn('delivered_at', 'bigint')
      .execute();
    await db.schema
      .createTable('service_monitor_deferred')
      .addColumn('location_id', 'text', (c) =>
        c.primaryKey().references('service_log_sources.id').onDelete('cascade'),
      )
      .addColumn('event_id', 'text', (c) =>
        c.notNull().references('service_monitor_events.id').onDelete('cascade'),
      )
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('service_monitor_deferred').execute();
    await db.schema.alterTable('service_monitor_notices').dropColumn('delivered_at').execute();
    await db.schema.dropTable('service_monitor_host_outages').execute();
    await db.schema.dropIndex('monitor_events_outage_locations').execute();
    await db.schema.alterTable('service_monitor_events').dropColumn('host_recovered_at').execute();
    await db.schema.alterTable('service_monitor_events').dropColumn('host_event_id').execute();
    await db.schema.dropTable('maintenance_window_servers').execute();
    await db.schema.dropTable('maintenance_windows').execute();
  },
};
