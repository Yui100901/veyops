import type { Migration } from 'kysely';
export interface FleetSchema {
  docker_fleet_batches: {
    id: string;
    kind: 'SYNC' | 'CLEAN' | 'EXPORT';
    actor: string;
    options: string;
    created_at: number;
    expires_at: number;
    attempt: number;
  };
  docker_fleet_items: {
    id: string;
    batch_id: string;
    server_id: string;
    name: string;
    item_kind: string;
    plan: string;
    status: string;
    message: string;
    digest: string | null;
    task_id: string | null;
    attempt: number;
    observed_at: number;
  };
  docker_fleet_pins: {
    engine_id: string;
    kind: string;
    name: string;
    actor: string;
    created_at: number;
  };
}
export const dockerFleet: Migration = {
  async up(db) {
    await db.schema
      .createTable('docker_fleet_batches')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('kind', 'text', (c) => c.notNull())
      .addColumn('actor', 'text', (c) => c.notNull())
      .addColumn('options', 'text', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('expires_at', 'bigint', (c) => c.notNull())
      .addColumn('attempt', 'integer', (c) => c.notNull())
      .execute();
    await db.schema
      .createTable('docker_fleet_items')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('batch_id', 'text', (c) =>
        c.notNull().references('docker_fleet_batches.id').onDelete('cascade'),
      )
      .addColumn('server_id', 'text', (c) => c.notNull())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('item_kind', 'text', (c) => c.notNull())
      .addColumn('plan', 'text', (c) => c.notNull())
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('message', 'text', (c) => c.notNull())
      .addColumn('digest', 'text')
      .addColumn('task_id', 'text')
      .addColumn('attempt', 'integer', (c) => c.notNull())
      .addColumn('observed_at', 'bigint', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('fleet_batch_host')
      .on('docker_fleet_items')
      .columns(['batch_id', 'server_id'])
      .execute();
    await db.schema.createIndex('fleet_task').on('docker_fleet_items').column('task_id').execute();
    await db.schema
      .createTable('docker_fleet_pins')
      .addColumn('engine_id', 'text', (c) => c.notNull())
      .addColumn('kind', 'text', (c) => c.notNull())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('actor', 'text', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addPrimaryKeyConstraint('fleet_pin_key', ['engine_id', 'kind', 'name'])
      .execute();
  },
  async down(db) {
    for (const name of ['docker_fleet_pins', 'docker_fleet_items', 'docker_fleet_batches'])
      await db.schema.dropTable(name).execute();
  },
};
