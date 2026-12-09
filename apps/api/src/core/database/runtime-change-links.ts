import type { Migration } from 'kysely';
export interface RuntimeChangeLink {
  operation_id: string;
  location_id: string;
  service_id: string | null;
  project_id: string | null;
}
// Source predicates bound the timeline before records from different modules are merged.
const lookupIndexes = [
  ['runtime_operations', 'created_at'],
  ['task_targets', 'started_at'],
  ['task_targets', 'finished_at'],
  ['deployment_records', 'started_at'],
  ['deployment_records', 'finished_at'],
  ['operation_schedule_runs', 'task_id'],
  ['execution_node_runs', 'task_id'],
] as const;
export const runtimeChangeLinks: Migration = {
  async up(db) {
    await db.schema
      .createTable('runtime_change_links')
      .addColumn('operation_id', 'text', (c) =>
        c.notNull().references('runtime_operations.id').onDelete('cascade'),
      )
      .addColumn('location_id', 'text', (c) => c.notNull())
      .addColumn('service_id', 'text')
      .addColumn('project_id', 'text')
      .addPrimaryKeyConstraint('runtime_change_identity', ['operation_id', 'location_id'])
      .execute();
    for (const [table, column] of lookupIndexes) {
      await db.schema
        .createIndex('event_changes_' + table + '_' + column)
        .on(table)
        .column(column)
        .execute();
    }
  },
  async down(db) {
    for (const [table, column] of lookupIndexes)
      await db.schema.dropIndex('event_changes_' + table + '_' + column).execute();
    await db.schema.dropTable('runtime_change_links').execute();
  },
};
