import type { Migration } from 'kysely';

export interface ConfigFileSchema {
  config_file_previews: {
    id: string;
    owner_id: string;
    created_at: number;
    expires_at: number;
    path: string;
    sensitive: number;
    validation: string;
    group_id: string | null;
    reference_server_id: string | null;
    source_digest: string;
    encrypted_source: string | null;
    targets_json: string;
    task_id: string | null;
  };
  config_file_changes: {
    id: string;
    task_id: string;
    preview_id: string;
    server_id: string;
    restore_of: string | null;
    result: string | null;
    restore_task_id: string | null;
  };
}

export const configFileMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('config_file_previews')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('owner_id', 'text', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('expires_at', 'bigint', (c) => c.notNull())
      .addColumn('path', 'text', (c) => c.notNull())
      .addColumn('sensitive', 'integer', (c) => c.notNull())
      .addColumn('validation', 'text', (c) => c.notNull())
      .addColumn('group_id', 'text')
      .addColumn('reference_server_id', 'text')
      .addColumn('source_digest', 'text', (c) => c.notNull())
      .addColumn('encrypted_source', 'text')
      .addColumn('targets_json', 'text', (c) => c.notNull())
      .addColumn('task_id', 'text', (c) => c.unique())
      .execute();
    await db.schema
      .createIndex('config_file_preview_expiry')
      .on('config_file_previews')
      .columns(['expires_at', 'id'])
      .execute();
    await db.schema
      .createTable('config_file_changes')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('task_id', 'text', (c) => c.notNull().references('tasks.id').onDelete('cascade'))
      .addColumn('preview_id', 'text', (c) => c.notNull().references('config_file_previews.id'))
      .addColumn('server_id', 'text', (c) => c.notNull())
      .addColumn('restore_of', 'text')
      .addColumn('result', 'text')
      .addColumn('restore_task_id', 'text')
      .addUniqueConstraint('config_file_change_target', ['task_id', 'server_id'])
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('config_file_changes').execute();
    await db.schema.dropTable('config_file_previews').execute();
  },
};
