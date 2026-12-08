import { sql, type Migration } from 'kysely';

export const monitorEventContextMigration: Migration = {
  async up(db) {
    await db.schema
      .alterTable('service_monitor_events')
      .addColumn('instances_json', 'text', (c) => c.notNull().defaultTo('[]'))
      .execute();
    await db.schema
      .alterTable('service_runtime_discovery')
      .addColumn('last_error', 'text')
      .execute();
    await sql`update service_runtime_discovery set last_error='上次接入未找到运行实例，可重新接入'
      where attempts > 0 and next_at is null and suppressed = 0
      and not exists (select 1 from service_log_sources s
        where s.monitor_id = service_runtime_discovery.service_id
        and s.server_id = service_runtime_discovery.server_id)`.execute(db);
    await db.schema
      .createTable('service_monitor_responses')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('event_id', 'text', (c) =>
        c.notNull().references('service_monitor_events.id').onDelete('cascade'),
      )
      .addColumn('plan_id', 'text', (c) => c.notNull().references('operation_plans.id'))
      .addColumn('task_id', 'text', (c) => c.references('tasks.id').onDelete('cascade'))
      .addColumn('run_id', 'text', (c) =>
        c.references('execution_flow_runs.id').onDelete('cascade'),
      )
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('monitor_responses_event')
      .on('service_monitor_responses')
      .column('event_id')
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('service_monitor_responses').execute();
    await db.schema.alterTable('service_runtime_discovery').dropColumn('last_error').execute();
    await db.schema.alterTable('service_monitor_events').dropColumn('instances_json').execute();
  },
};
