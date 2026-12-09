import type { Migration } from 'kysely';

export interface MountCapacitySchema {
  mount_capacity_hosts: {
    server_id: string;
    used_percent: number;
    consecutive_samples: number;
    state_json: string;
  };
  mount_capacity_events: {
    id: string;
    server_id: string;
    mount: string;
    kind: 'LOW' | 'RECOVERED';
    used_percent: number;
    available_bytes: number;
    created_at: number;
  };
  mount_capacity_notices: {
    id: string;
    event_id: string;
    user_id: string;
    read_at: number | null;
  };
}

export const mountCapacityMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('mount_capacity_hosts')
      .addColumn('server_id', 'text', (c) =>
        c.primaryKey().references('servers.id').onDelete('cascade'),
      )
      .addColumn('used_percent', 'integer', (c) => c.notNull().defaultTo(90))
      .addColumn('consecutive_samples', 'integer', (c) => c.notNull().defaultTo(3))
      .addColumn('state_json', 'text', (c) => c.notNull().defaultTo('[]'))
      .execute();
    await db.schema
      .createTable('mount_capacity_events')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('server_id', 'text', (c) =>
        c.notNull().references('servers.id').onDelete('cascade'),
      )
      .addColumn('mount', 'text', (c) => c.notNull())
      .addColumn('kind', 'text', (c) => c.notNull())
      .addColumn('used_percent', 'integer', (c) => c.notNull())
      .addColumn('available_bytes', 'bigint', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .execute();
    await db.schema
      .createIndex('mount_capacity_events_server')
      .on('mount_capacity_events')
      .columns(['server_id', 'created_at'])
      .execute();
    await db.schema
      .createTable('mount_capacity_notices')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('event_id', 'text', (c) =>
        c.notNull().references('mount_capacity_events.id').onDelete('cascade'),
      )
      .addColumn('user_id', 'text', (c) => c.notNull().references('users.id').onDelete('cascade'))
      .addColumn('read_at', 'bigint')
      .addUniqueConstraint('mount_capacity_event_receipt', ['event_id', 'user_id'])
      .execute();
    await db.schema
      .createIndex('mount_capacity_notices_user')
      .on('mount_capacity_notices')
      .columns(['user_id', 'read_at'])
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('mount_capacity_notices').execute();
    await db.schema.dropTable('mount_capacity_events').execute();
    await db.schema.dropTable('mount_capacity_hosts').execute();
  },
};
