import type { Migration } from 'kysely';
export const credentialUsageMigration: Migration = {
  async up(db) {
    await db.schema
      .alterTable('execution_graph_versions')
      .addColumn('credential_paths_json', 'text')
      .execute();
    await db.schema
      .createTable('credential_usage_checks')
      .addColumn('credential_id', 'text', (c) =>
        c.notNull().references('credentials.id').onDelete('cascade'),
      )
      .addColumn('consumer', 'text', (c) => c.notNull())
      .addColumn('stamp', 'text', (c) => c.notNull())
      .addColumn('status', 'text', (c) => c.notNull())
      .addColumn('checked_at', 'bigint', (c) => c.notNull())
      .addPrimaryKeyConstraint('credential_usage_check_key', ['credential_id', 'consumer'])
      .execute();
  },
  async down(db) {
    await db.schema
      .alterTable('execution_graph_versions')
      .dropColumn('credential_paths_json')
      .execute();
    await db.schema.dropTable('credential_usage_checks').execute();
  },
};
