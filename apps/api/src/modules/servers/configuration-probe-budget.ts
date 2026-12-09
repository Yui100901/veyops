import { createHash, randomUUID } from 'node:crypto';
import { setTimeout as delay } from 'node:timers/promises';
import { ServiceUnavailableException } from '@nestjs/common';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import type { ConfigurationSample } from './configuration-comparison';

type Claim = { lease: string } | { waitFor: string | null } | { sample: ConfigurationSample };

export function configurationIdentity(target: SshTarget) {
  return createHash('sha256')
    .update(
      JSON.stringify([
        target.id,
        target.host,
        target.port,
        target.username,
        target.hostKeyFingerprint,
        target.credentialId,
        target.credentialNonce,
      ]),
    )
    .digest('hex');
}

// Serialize only admission. Probing and waiting hold no transaction or database connection.
async function claim(
  db: Kysely<Database>,
  target: SshTarget,
  identity: string,
  automatic: boolean,
  limit: number,
  waitFor: string | null,
  requestedAt: number,
): Promise<Claim> {
  return db.transaction().execute(async (tx) => {
    await tx.updateTable('configuration_probe_guard').set({ id: 1 }).where('id', '=', 1).execute();
    const now = Date.now();
    const row = await tx
      .selectFrom('configuration_probe_hosts')
      .selectAll()
      .where('server_id', '=', target.id)
      .executeTakeFirst();
    const cached =
      row?.sample_json &&
      row.result_identity === identity &&
      (row.result_lease === waitFor || Number(row.completed_at) > requestedAt);
    if (!cached) {
      if (row?.lease && Number(row.lease_until) > now)
        return { waitFor: row.identity_key === identity ? row.lease : null };
      const active = await tx
        .selectFrom('configuration_probe_hosts')
        .select((eb) => eb.fn.countAll<number>().as('n'))
        .where('lease_until', '>', now)
        .executeTakeFirstOrThrow();
      if (Number(active.n) >= limit) return { waitFor: null };
    }
    // Repeat enrollment checks after any queue wait and before releasing cached facts or
    // authorizing an SSH connection. Never cache a refused automatic grant for manual callers.
    if (!(await sampleAllowed(tx, target, automatic))) return { sample: unavailableSample(target) };
    if (cached) return { sample: JSON.parse(row.sample_json!) as ConfigurationSample };
    const lease = randomUUID();
    const values = { lease, lease_until: now + 45_000, identity_key: identity };
    await tx
      .insertInto('configuration_probe_hosts')
      .values({
        server_id: target.id,
        ...values,
        result_lease: null,
        completed_at: null,
        result_identity: null,
        sample_json: null,
      })
      .onConflict((oc) => oc.column('server_id').doUpdateSet(values))
      .execute();
    return { lease };
  });
}

export function unavailableSample(target: SshTarget): ConfigurationSample {
  return {
    serverId: target.id,
    serverName: target.name,
    sampledAt: Date.now(),
    status: 'UNAVAILABLE',
    facts: {},
  };
}

export async function sampleAllowed(db: Kysely<Database>, target: SshTarget, automatic: boolean) {
  if (!target.credentialId || !target.credentialNonce || !target.hostKeyFingerprint) return false;
  const enrolled = await db
    .selectFrom('servers as s')
    .innerJoin('credentials as c', 'c.id', 's.credential_id')
    .select('s.id')
    .where('s.id', '=', target.id)
    .where('s.is_active', '=', 1)
    .where('s.host', '=', target.host)
    .where('s.port', '=', target.port)
    .where('s.username', '=', target.username)
    .where('s.host_key_fingerprint', '=', target.hostKeyFingerprint)
    .where('c.id', '=', target.credentialId)
    .where('c.nonce', '=', target.credentialNonce)
    .where('c.status', '=', 'ACTIVE')
    .where('c.type', 'in', ['SSH_PASSWORD', 'SSH_KEY'])
    .$if(automatic, (query) =>
      query.whereRef('s.automatic_execution_credential_nonce', '=', 'c.nonce'),
    )
    .executeTakeFirst();
  return !!enrolled;
}

export async function sampleWithBudget(
  db: Kysely<Database>,
  target: SshTarget,
  identity: string,
  automatic: boolean,
  limit: number,
  requestedAt: number,
  stop: AbortSignal,
  sample: (signal: AbortSignal) => Promise<ConfigurationSample>,
): Promise<ConfigurationSample> {
  let waitFor: string | null = null;
  let pollMs = 75;
  while (!stop.aborted) {
    const request = await claim(db, target, identity, automatic, limit, waitFor, requestedAt);
    if ('sample' in request) return request.sample;
    if ('waitFor' in request) {
      waitFor = request.waitFor;
      await delay(pollMs, undefined, { signal: stop });
      pollMs = Math.min(750, pollMs * 2);
      continue;
    }
    // The SSH timeout is 15s. Include credential lookup and leave time for the owner to release
    // before another worker can take the 45s crash lease.
    let saved = false;
    try {
      if (stop.aborted) break;
      const value = await sample(AbortSignal.any([stop, AbortSignal.timeout(20_000)]));
      if (stop.aborted) break;
      const completedAt = Date.now();
      const write = await db
        .updateTable('configuration_probe_hosts')
        .set({
          lease: null,
          lease_until: 0,
          result_lease: request.lease,
          result_identity: identity,
          sample_json: JSON.stringify(value),
          completed_at: completedAt,
        })
        .where('server_id', '=', target.id)
        .where('lease', '=', request.lease)
        .where('lease_until', '>', completedAt)
        .executeTakeFirst();
      if (Number(write.numUpdatedRows) !== 1)
        throw new ServiceUnavailableException('配置采样租约已到期，请重新盘点');
      saved = true;
      return value;
    } finally {
      if (!saved)
        await db
          .updateTable('configuration_probe_hosts')
          .set({ lease: null, lease_until: 0 })
          .where('server_id', '=', target.id)
          .where('lease', '=', request.lease)
          .execute();
    }
  }
  throw new ServiceUnavailableException('服务器配置采集器正在停止');
}
