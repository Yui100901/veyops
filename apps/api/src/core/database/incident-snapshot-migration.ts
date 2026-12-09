import type { Migration } from 'kysely';
export interface IncidentSnapshotTable {
  id: string;
  server_id: string;
  server_name: string;
  started_at: number;
  finished_at: number | null;
  status: string;
  data_json: string | null;
}
export const incidentSnapshotMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('incident_snapshots')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('server_id', 'text', (c) =>
        c.notNull().references('servers.id').onDelete('cascade'),
      )
      .addColumn('server_name', 'text', (c) => c.notNull())
      .addColumn('started_at', 'bigint', (c) => c.notNull())
      .addColumn('finished_at', 'bigint')
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('data_json', 'text')
      .execute();
    await db.schema
      .createIndex('incident_snapshot_host_time')
      .on('incident_snapshots')
      .columns(['server_id', 'started_at'])
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('incident_snapshots').execute();
  },
};
