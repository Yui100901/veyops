import type { Migration } from 'kysely';
export const addressDiagnosticsMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('address_diagnostic_rows')
      .addColumn('report_id', 'text', (c) => c.notNull())
      .addColumn('address_id', 'text', (c) =>
        c.notNull().references('service_addresses.id').onDelete('cascade'),
      )
      .addColumn('location', 'text', (c) => c.notNull())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('url', 'text', (c) => c.notNull())
      .addColumn('revision', 'integer', (c) => c.notNull())
      .addColumn('created_at', 'bigint', (c) => c.notNull())
      .addColumn('checked_at', 'bigint')
      .addColumn('result_json', 'text')
      .addPrimaryKeyConstraint('address_diagnostic_key', ['report_id', 'location'])
      .execute();
    await db.schema
      .createIndex('address_diagnostic_history')
      .on('address_diagnostic_rows')
      .columns(['address_id', 'created_at'])
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('address_diagnostic_rows').execute();
  },
};
