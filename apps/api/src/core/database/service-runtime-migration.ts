import type { Kysely, Migration } from 'kysely';
import type { Database } from './schema';

export const serviceRuntimeMigration: Migration = {
  async up(db) {
    await db.schema.alterTable('services').addColumn('runtime_name', 'text').execute();
    await db.schema
      .alterTable('services')
      .addColumn('log_settings_json', 'text', (column) =>
        column.notNull().defaultTo('{"enabled":false,"mode":"DOCKER","serverIds":[]}'),
      )
      .execute();
    const database = db as Kysely<Database>;
    const services = await database
      .selectFrom('services as s')
      .innerJoin('projects as p', 'p.id', 's.project_id')
      .select(['s.id', 's.slug', 'p.slug as projectSlug'])
      .orderBy('s.created_at')
      .orderBy('s.id')
      .execute();
    const assigned = new Set<string>();
    for (const service of services) {
      const base = service.projectSlug + '.' + service.slug;
      const name = assigned.has(base) ? base + '.' + service.id : base;
      assigned.add(name);
      await database
        .updateTable('services')
        .set({ runtime_name: name })
        .where('id', '=', service.id)
        .execute();
    }
    await db.schema
      .createIndex('services_runtime_name_unique')
      .unique()
      .on('services')
      .column('runtime_name')
      .execute();
  },
  async down(db) {
    await db.schema.dropIndex('services_runtime_name_unique').execute();
    await db.schema.alterTable('services').dropColumn('log_settings_json').execute();
    await db.schema.alterTable('services').dropColumn('runtime_name').execute();
  },
};
