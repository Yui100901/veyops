import { sql, type Migration } from 'kysely';
export type RecreationStatus =
  'PREVIEW' | 'RUNNING' | 'SUCCEEDED' | 'FAILED' | 'RESTORING' | 'RESTORED' | 'NEEDS_RECOVERY';
export interface RecreationRow {
  id: string;
  server_id: string;
  actor_id: string;
  engine_id: string;
  container_id: string;
  candidate_id: string | null;
  summary_json: string;
  fingerprint: string;
  status: RecreationStatus;
  step: string;
  cutover: number;
  lease: string | null;
  message: string;
  created_at: number;
  updated_at: number;
}
export const containerRecreations: Migration = {
  async up(db) {
    await db.schema
      .createTable('container_recreations')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('server_id', 'text', (c) =>
        c.notNull().references('servers.id').onDelete('cascade'),
      )
      .addColumn('actor_id', 'text', (c) => c.notNull())
      .addColumn('engine_id', 'text', (c) => c.notNull())
      .addColumn('container_id', 'text', (c) => c.notNull())
      .addColumn('candidate_id', 'text')
      .addColumn('summary_json', 'text', (c) => c.notNull())
      .addColumn('fingerprint', 'text', (c) => c.notNull())
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('step', 'text', (c) => c.notNull())
      .addColumn('cutover', 'integer', (c) => c.notNull())
      .addColumn('lease', 'text')
      .addColumn('message', 'text', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('updated_at', 'bigint', (c) => c.notNull())
      .execute();
    await sql`create unique index container_recreation_owner on container_recreations(engine_id,container_id) where status in ('RUNNING','RESTORING','NEEDS_RECOVERY')`.execute(
      db,
    );
    await db.schema
      .createIndex('container_recreation_recent')
      .on('container_recreations')
      .columns(['server_id', 'updated_at'])
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('container_recreations').execute();
  },
};
