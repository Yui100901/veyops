import type { Migration } from 'kysely';
export interface MountReportRow {
  id: string;
  server_id: string;
  server_name: string;
  started_at: number;
  finished_at: number | null;
  status: string;
  report_json: string | null;
}
export const dockerMountReports: Migration = {
  async up(db) {
    await db.schema
      .createTable('docker_mount_reports')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('server_id', 'text', (c) =>
        c.notNull().references('servers.id').onDelete('cascade'),
      )
      .addColumn('server_name', 'text', (c) => c.notNull())
      .addColumn('started_at', 'bigint', (c) => c.notNull())
      .addColumn('finished_at', 'bigint')
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('report_json', 'text')
      .execute();
    await db.schema
      .createIndex('docker_mount_host_time')
      .on('docker_mount_reports')
      .columns(['server_id', 'started_at'])
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('docker_mount_reports').execute();
  },
};
