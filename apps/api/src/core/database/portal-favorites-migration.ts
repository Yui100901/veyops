import type { Migration } from 'kysely';

export interface PortalFavoritesSchema {
  service_portal_favorites: { user_id: string; service_id: string };
}

export const portalFavoritesMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('service_portal_favorites')
      .addColumn('user_id', 'text', (c) => c.notNull().references('users.id').onDelete('cascade'))
      .addColumn('service_id', 'text', (c) =>
        c.notNull().references('services.id').onDelete('cascade'),
      )
      .addPrimaryKeyConstraint('service_portal_favorites_pk', ['user_id', 'service_id'])
      .execute();
    await db.schema
      .createIndex('service_portal_favorites_service')
      .on('service_portal_favorites')
      .column('service_id')
      .execute();
  },
  async down(db) {
    await db.schema.dropTable('service_portal_favorites').execute();
  },
};
