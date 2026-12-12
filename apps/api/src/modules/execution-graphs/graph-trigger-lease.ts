import { randomUUID } from 'node:crypto';
import { AsyncLocalStorage } from 'node:async_hooks';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';

const key = 'execution-graphs:trigger-pump';
const leaseMs = 120_000;
const active = new AsyncLocalStorage<string>();
class LostOwnership extends Error {}

// Scope the fencing token to a single pass. An expired owner cannot finish a
// provider poll or reject a pending delivery after another replica takes over.
export async function withTriggerLease(db: Kysely<Database>, work: () => Promise<void>) {
  const token = JSON.stringify(randomUUID());
  const now = Date.now();
  const row = await db
    .insertInto('system_settings')
    .values({ key, value_json: token, updated_at: now })
    .onConflict((c) =>
      c
        .column('key')
        .doUpdateSet({ value_json: token, updated_at: now })
        .where('system_settings.updated_at', '<=', now - leaseMs),
    )
    .returning('key')
    .executeTakeFirst();
  if (!row) return;
  let refresh: Promise<void> | undefined;
  const heartbeat = setInterval(() => {
    refresh ??= renewTriggerLease(db, token)
      .catch(() => {
        /* Every write checks the current token again in its transaction. */
      })
      .finally(() => {
        refresh = undefined;
      });
  }, leaseMs / 4);
  heartbeat.unref();
  try {
    await active.run(token, work);
  } catch (e) {
    if (!(e instanceof LostOwnership)) throw e;
  } finally {
    clearInterval(heartbeat);
    await refresh;
    await db
      .deleteFrom('system_settings')
      .where('key', '=', key)
      .where('value_json', '=', token)
      .execute();
  }
}

export async function renewTriggerLease(tx: Kysely<Database>, token = active.getStore()) {
  if (!token) return;
  const now = Date.now();
  const row = await tx
    .updateTable('system_settings')
    .set({ updated_at: now })
    .where('key', '=', key)
    .where('value_json', '=', token)
    .where('updated_at', '>', now - leaseMs)
    .returning('key')
    .executeTakeFirst();
  if (!row) throw new LostOwnership();
}
