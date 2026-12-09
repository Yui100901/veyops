import type { Migration } from 'kysely';

export interface SavedTargetsTable {
  id: string;
  name: string;
  tags_json: string;
  include_json: string;
  exclude_json: string;
  revision: number;
  created_by: string;
  confirmed_json: string | null;
  confirmed_at: number | null;
}

export const savedTargetMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('saved_targets')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('tags_json', 'text', (c) => c.notNull())
      .addColumn('include_json', 'text', (c) => c.notNull())
      .addColumn('exclude_json', 'text', (c) => c.notNull())
      .addColumn('revision', 'integer', (c) => c.notNull())
      .addColumn('created_by', 'text', (c) => c.notNull().references('users.id'))
      .addColumn('confirmed_json', 'text')
      .addColumn('confirmed_at', 'bigint')
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('saved_targets').execute();
  },
};
