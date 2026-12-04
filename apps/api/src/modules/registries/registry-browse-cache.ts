import type { Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';

export async function cacheRegistryPage(
  tx: Transaction<Database>,
  registryId: string,
  repository: string | undefined,
  after: string | undefined,
  page: { entries: string[]; next?: string },
) {
  const names = new Set(page.entries);
  // Registry V2 uses bytewise lexical cursors. Compare ASCII refs here so database locale
  // differences cannot evict a different page. Opaque continuations can only confirm presence.
  const authoritativeRange = !page.next || (names.has(page.next) && (!after || page.next > after));
  const missing = (name: string) =>
    authoritativeRange &&
    !names.has(name) &&
    (!after || name > after) &&
    (!page.next || name <= page.next);
  const repos = tx.selectFrom('registry_repositories').where('registry_id', '=', registryId);
  const insertRepos = tx.insertInto('registry_repositories');
  if (repository === undefined) {
    const obsolete = (await repos.select('repository').execute())
      .map((r) => r.repository)
      .filter(missing);
    for (let i = 0; i < obsolete.length; i += 200) {
      await tx
        .deleteFrom('registry_repositories')
        .where('registry_id', '=', registryId)
        .where('repository', 'in', obsolete.slice(i, i + 200))
        .execute();
    }
    const rows = Array.from(names, (repository) => ({ registry_id: registryId, repository }));
    for (let i = 0; i < rows.length; i += 200) {
      await insertRepos
        .values(rows.slice(i, i + 200))
        .onConflict((oc) => oc.doNothing())
        .execute();
    }
    return;
  }
  await insertRepos
    .values({ registry_id: registryId, repository })
    .onConflict((oc) => oc.doNothing())
    .execute();
  const obsolete = (
    await tx
      .selectFrom('registry_tags')
      .where('registry_id', '=', registryId)
      .where('repository', '=', repository)
      .select('tag')
      .execute()
  )
    .map((r) => r.tag)
    .filter(missing);
  for (let i = 0; i < obsolete.length; i += 200) {
    await tx
      .deleteFrom('registry_tags')
      .where('registry_id', '=', registryId)
      .where('repository', '=', repository)
      .where('tag', 'in', obsolete.slice(i, i + 200))
      .execute();
  }
  const rows = Array.from(names, (tag) => ({
    registry_id: registryId,
    repository,
    tag,
    page_after: after ?? null,
  }));
  for (let i = 0; i < rows.length; i += 200) {
    await tx
      .insertInto('registry_tags')
      .values(rows.slice(i, i + 200))
      .onConflict((oc) =>
        oc.columns(['registry_id', 'repository', 'tag']).doUpdateSet({ page_after: after ?? null }),
      )
      .execute();
  }
}
