import type { Migration } from 'kysely';
import { sql } from 'kysely';

export type GitProvider = 'GITHUB' | 'GITLAB' | 'GITEA';
export interface GitSourcesSchema {
  git_sources: {
    id: string;
    name: string;
    provider: GitProvider;
    instance: string;
    account: string;
    credential_id: string | null;
    share_private: number;
    enabled: number;
    state: 'NEW' | 'SYNCING' | 'READY' | 'PARTIAL' | 'DENIED';
    last_success: number | null;
    sync_id: string | null;
    started_at: number | null;
    cache_nonce: string | null;
  };
  git_source_repos: {
    source_id: string;
    remote_id: string;
    owner: string;
    full_path: string;
    name: string;
    description: string;
    web_url: string;
    clone_url: string;
    default_branch: string | null;
    visibility: 'public' | 'private' | 'internal';
    archived: number;
  };
}
export const gitSourcesMigration: Migration = {
  async up(db) {
    await db.schema
      .createTable('git_sources')
      .addColumn('id', 'text', (c) => c.primaryKey())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('provider', 'text', (c) => c.notNull())
      .addColumn('instance', 'text', (c) => c.notNull())
      .addColumn('account', 'text', (c) => c.notNull())
      .addColumn('credential_id', 'text', (c) =>
        c.references('credentials.id').onDelete('restrict'),
      )
      .addColumn('share_private', 'integer', (c) => c.notNull())
      .addColumn('enabled', 'integer', (c) => c.notNull())
      .addColumn('state', 'text', (c) => c.notNull())
      .addColumn('last_success', 'bigint')
      .addColumn('started_at', 'bigint')
      .addColumn('sync_id', 'text')
      .addColumn('cache_nonce', 'text')
      .execute();
    await db.schema
      .createTable('git_source_repos')
      .addColumn('source_id', 'text', (c) =>
        c.notNull().references('git_sources.id').onDelete('cascade'),
      )
      .addColumn('remote_id', 'text', (c) => c.notNull())
      .addColumn('owner', 'text', (c) => c.notNull())
      .addColumn('full_path', 'text', (c) => c.notNull())
      .addColumn('name', 'text', (c) => c.notNull())
      .addColumn('description', 'text', (c) => c.notNull())
      .addColumn('web_url', 'text', (c) => c.notNull())
      .addColumn('clone_url', 'text', (c) => c.notNull())
      .addColumn('default_branch', 'text')
      .addColumn('visibility', 'text', (c) => c.notNull())
      .addColumn('archived', 'integer', (c) => c.notNull())
      .addPrimaryKeyConstraint('git_source_repo_pk', ['source_id', 'remote_id'])
      .execute();
    await db.schema
      .createIndex('git_source_paths')
      .on('git_source_repos')
      .columns(['source_id', 'full_path'])
      .execute();
    for (const name of ['git_source_id', 'git_instance', 'git_remote_id'])
      await db.schema.alterTable('repositories').addColumn(name, 'text').execute();
    await sql`create unique index project_git_remote on repositories(project_id,git_instance,git_remote_id) where archived_at is null and git_remote_id is not null`.execute(
      db,
    );
  },
  async down(db) {
    await db.schema.dropIndex('project_git_remote').execute();
    for (const name of ['git_remote_id', 'git_instance', 'git_source_id'])
      await db.schema.alterTable('repositories').dropColumn(name).execute();
    await db.schema.dropTable('git_source_repos').execute();
    await db.schema.dropTable('git_sources').execute();
  },
};
