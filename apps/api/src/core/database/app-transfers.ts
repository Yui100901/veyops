import type { Migration } from 'kysely';
export interface PackageRow {
  id: string;
  name: string;
  summary_json: string;
  bytes: number;
  created_at: number;
  actor_id: string;
  signature: string;
}
export interface TransferRow {
  id: string;
  kind: 'BACKUP' | 'RESTORE';
  server_id: string;
  engine_id: string;
  endpoint: string;
  actor_id: string;
  package_id: string;
  request_json: string;
  fingerprint: string;
  expires_at: number;
  task_id: string | null;
}
export interface TransferItem {
  plan_id: string;
  kind: string;
  name: string;
  status: string;
  detail: string;
  updated_at: number;
}
export const appTransfers: Migration = {
  async up(db) {
    await db.schema
      .createTable('docker_app_packages')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('summary_json', 'text', (c) => c.notNull())
      .addColumn('bytes', 'bigint', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('actor_id', 'text', (c) => c.notNull())
      .addColumn('signature', 'text', (c) => c.notNull())
      .execute();
    await db.schema
      .createTable('docker_app_transfers')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('kind', 'text', (c) => c.notNull())
      .addColumn('server_id', 'text', (c) => c.notNull())
      .addColumn('engine_id', 'text', (c) => c.notNull())
      .addColumn('endpoint', 'text', (c) => c.notNull())
      .addColumn('actor_id', 'text', (c) => c.notNull())
      .addColumn('package_id', 'text', (c) => c.notNull())
      .addColumn('request_json', 'text', (c) => c.notNull())
      .addColumn('fingerprint', 'text', (c) => c.notNull())
      .addColumn('expires_at', 'bigint', (c) => c.notNull())
      .addColumn('task_id', 'text')
      .execute();
    await db.schema
      .createIndex('docker_app_transfer_tasks')
      .on('docker_app_transfers')
      .column('task_id')
      .unique()
      .execute();
    await db.schema
      .createIndex('docker_app_transfer_expiry')
      .on('docker_app_transfers')
      .column('expires_at')
      .execute();
    await db.schema
      .createTable('docker_app_transfer_items')
      .addColumn('plan_id', 'text', (c) =>
        c.notNull().references('docker_app_transfers.id').onDelete('cascade'),
      )
      .addColumn('kind', 'text', (c) => c.notNull())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('detail', 'text', (c) => c.notNull())
      .addColumn('updated_at', 'bigint', (c) => c.notNull())
      .addPrimaryKeyConstraint('docker_app_item_key', ['plan_id', 'kind', 'name'])
      .execute();
  },
  async down(db) {
    for (const table of [
      'docker_app_transfer_items',
      'docker_app_transfers',
      'docker_app_packages',
    ])
      await db.schema.dropTable(table).execute();
  },
};
