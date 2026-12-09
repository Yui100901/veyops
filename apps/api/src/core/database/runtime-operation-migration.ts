import { sql, type Migration } from 'kysely';
import type { RuntimeAction } from '../../modules/service-logs/host-runtime-inventory';
import type { ServiceLogType } from '../../modules/service-logs/service-log-config';

export interface RuntimeOperationRow {
  id: string;
  server_id: string;
  actor_id: string;
  type: ServiceLogType;
  instance_id: string;
  name: string;
  action: RuntimeAction;
  status: 'PROCESSING' | 'SUCCEEDED' | 'FAILED' | 'UNCERTAIN';
  engine_id: string | null;
  observed: string | null;
  observed_at: number | null;
  created_at: number;
}

export const runtimeOperationMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('runtime_operations')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('server_id', 'text', (c) =>
        c.notNull().references('servers.id').onDelete('cascade'),
      )
      .addColumn('actor_id', 'text', (c) => c.notNull())
      .addColumn('type', 'text', (c) => c.notNull())
      .addColumn('instance_id', 'text', (c) => c.notNull())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('action', 'text', (c) => c.notNull())
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('observed', 'text')
      .addColumn('observed_at', 'bigint')
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .execute();
    await sql`create unique index runtime_operations_active on runtime_operations(server_id,type,instance_id) where status='PROCESSING'`.execute(
      db,
    );
    await db.schema
      .createIndex('runtime_operations_recent')
      .on('runtime_operations')
      .columns(['server_id', 'created_at'])
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('runtime_operations').execute();
  },
};

export const runtimeEngineIdentity: Migration = {
  async up(db) {
    await db.schema.alterTable('runtime_operations').addColumn('engine_id', 'text').execute();
  },
  async down(db) {
    await db.schema.alterTable('runtime_operations').dropColumn('engine_id').execute();
  },
};
