import {
  BadRequestException,
  ConflictException,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import type { Kysely, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { AuditService } from '../audit/audit.service';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import { operationProjectId } from '../projects/project-guards';
import { graphUnscopedArtifactServiceSlug } from '../pipelines/delivery-execution-profile';
import { resolvedAddress } from '../projects/service-addresses';
import { recordAddressProbeAlerts } from '../notifications/address-probe-alerts';
import {
  displayedProbe,
  type AddressProbeSummary,
  type ProbeJob,
  type ProbeObservation,
} from './address-probe.types';

function addressQuery(db: Kysely<Database>) {
  return db
    .selectFrom('service_addresses as a')
    .innerJoin('services as s', 's.id', 'a.service_id')
    .innerJoin('projects as p', 'p.id', 's.project_id')
    .leftJoin('servers as bound', 'bound.id', 'a.binding_server_id')
    .leftJoin('address_probes as probe', 'probe.address_id', 'a.id')
    .leftJoin('servers as observer', 'observer.id', 'probe.server_id')
    .where('p.deleted_at', 'is', null)
    .where('p.id', '!=', operationProjectId)
    .where('s.archived_at', 'is', null)
    .where('s.slug', '!=', graphUnscopedArtifactServiceSlug)
    .select([
      'a.id',
      'a.name',
      'a.url',
      's.id as serviceId',
      'p.id as projectId',
      'a.binding_json as bindingJson',
      'a.binding_server_id as bindingServerId',
      'bound.host as serverHost',
      'probe.revision',
      'probe.enabled',
      'probe.server_id as serverId',
      'observer.name as serverName',
      'probe.interval_seconds as intervalSeconds',
      'probe.failure_threshold as failureThreshold',
      'probe.certificate_days as certificateWarningDays',
      'probe.lease',
      'probe.lease_until as leaseUntil',
      'probe.current_json as currentJson',
    ]);
}

function byAddress(db: Kysely<Database>, id: string, lock = false) {
  const q = addressQuery(db).where('a.id', '=', id);
  // Project edits/deletion take the address before its dependent probe rows. Preserve
  // this order before inserting observations/receipts with foreign keys to the address.
  return (lock ? q.forUpdate('a') : q).executeTakeFirst();
}
async function address(db: Kysely<Database>, id: string, lock = false) {
  const row = await byAddress(db, id, lock);
  if (!row) throw new NotFoundException('服务访问地址不存在');
  return row;
}

type Address = Awaited<ReturnType<typeof address>>;
function configuration(row: Address) {
  const { url } = resolvedAddress(row);
  const serverId = row.serverId;
  const revision = row.revision ?? 0;
  const certificateWarningDays = row.certificateWarningDays ?? 30;
  const summary = displayedProbe(
    url,
    revision,
    serverId,
    row.serverName,
    certificateWarningDays,
    row.currentJson,
  );
  return {
    addressId: row.id,
    url,
    revision,
    serverId,
    locationName: summary.locationName,
    enabled: row.enabled === 1,
    intervalSeconds: row.intervalSeconds ?? 300,
    failureThreshold: row.failureThreshold ?? 3,
    certificateWarningDays,
    summary: row.enabled === 1 ? summary : null,
  };
}

export async function authorizedTarget(
  db: Kysely<Database>,
  id: string,
): Promise<SshTarget | null> {
  const target = await db
    .selectFrom('servers as s')
    .innerJoin('credentials as c', 'c.id', 's.credential_id')
    .where('s.id', '=', id)
    .where('s.is_active', '=', 1)
    .whereRef('s.automatic_execution_credential_nonce', '=', 'c.nonce')
    .where('s.host_key_fingerprint', 'is not', null)
    .where('c.status', '=', 'ACTIVE')
    .where('c.type', 'in', ['SSH_PASSWORD', 'SSH_KEY'])
    .select([
      's.id',
      's.name',
      's.host',
      's.port',
      's.username',
      'c.id as credentialId',
      'c.nonce as credentialNonce',
      's.host_key_fingerprint as hostKeyFingerprint',
    ])
    .executeTakeFirst();
  return target?.hostKeyFingerprint && target.credentialNonce ? target : null;
}

export function sameTarget(target: SshTarget | null, current: SshTarget | null) {
  return (
    target !== null &&
    current !== null &&
    target.id === current.id &&
    target.host === current.host &&
    target.port === current.port &&
    target.username === current.username &&
    target.hostKeyFingerprint === current.hostKeyFingerprint &&
    target.credentialId === current.credentialId &&
    target.credentialNonce === current.credentialNonce
  );
}
function currentClaim(row: Address | undefined, job: ProbeJob, now: number) {
  return (
    row?.enabled === 1 &&
    row.lease === job.lease &&
    (row.leaseUntil ?? 0) > now &&
    row.revision === job.revision &&
    row.serverId === job.serverId &&
    resolvedAddress(row).url === job.url
  );
}

async function admission(tx: Transaction<Database>) {
  await tx.updateTable('address_probe_guard').set({ id: 1 }).where('id', '=', 1).execute();
}

export interface ProbeSettings {
  enabled: boolean;
  expectedRevision: number;
  expectedUrl?: string;
  serverId: string | null;
  intervalSeconds: number;
  failureThreshold: number;
  certificateWarningDays: number;
}

@Injectable()
export class AddressProbesService {
  constructor(
    private readonly database: DatabaseService,
    private readonly audit: AuditService,
  ) {}

  async get(id: string) {
    return configuration(await address(this.database.db, id));
  }

  async diagnosticAddress(tx: Transaction<Database>, id: string, initialize = false) {
    const row = await byAddress(tx, id, this.database.client === 'postgres');
    if (!row) return null;
    if (initialize && row.revision === null) {
      await tx
        .insertInto('address_probes')
        .values({
          address_id: id,
          revision: 0,
          enabled: 0,
          server_id: null,
          interval_seconds: 300,
          failure_threshold: 3,
          certificate_days: 30,
          next_at: 0,
          lease: null,
          lease_until: 0,
          current_json: null,
        })
        .execute();
    }
    return configuration(row);
  }

  async configure(id: string, input: ProbeSettings, userId: string) {
    return this.database.db.transaction().execute(async (tx) => {
      await admission(tx);
      const row = await address(tx, id, this.database.client === 'postgres');
      const old = configuration(row);
      if (input.expectedUrl !== undefined && input.expectedUrl !== old.url)
        throw new ConflictException('服务地址已变化，请载入最新设置');
      if (old.revision !== input.expectedRevision)
        throw new ConflictException('地址探测设置已更新，请刷新后再保存');
      if (input.enabled) {
        const url = URL.parse(old.url);
        if (
          !url ||
          !['http:', 'https:'].includes(url.protocol) ||
          !url.hostname ||
          url.username ||
          url.password
        )
          throw new BadRequestException('请先登记不含凭据的 HTTP(S) 服务地址');
      }
      const serverId = input.serverId?.toLowerCase() ?? null;
      if (input.enabled && serverId && !(await authorizedTarget(tx, serverId)))
        throw new BadRequestException('请选择已授权自动执行的启用服务器');
      if (
        !input.enabled &&
        serverId &&
        serverId !== old.serverId &&
        !(await authorizedTarget(tx, serverId))
      )
        throw new BadRequestException('无效的探测位置');
      if (
        old.enabled === input.enabled &&
        serverId === old.serverId &&
        old.intervalSeconds === input.intervalSeconds &&
        old.failureThreshold === input.failureThreshold &&
        old.certificateWarningDays === input.certificateWarningDays
      )
        return old;
      const revision = old.revision + 1;
      const values = {
        revision,
        enabled: Number(input.enabled),
        server_id: serverId,
        interval_seconds: input.intervalSeconds,
        failure_threshold: input.failureThreshold,
        certificate_days: input.certificateWarningDays,
        next_at: 0,
        lease: null,
        lease_until: 0,
        current_json: null,
      };
      if (row.revision === null) {
        await tx
          .insertInto('address_probes')
          .values({ address_id: id, ...values })
          .execute();
      } else {
        const updated = await tx
          .updateTable('address_probes')
          .set(values)
          .where('address_id', '=', id)
          .where('revision', '=', old.revision)
          .executeTakeFirst();
        if (updated.numUpdatedRows !== 1n)
          throw new ConflictException('服务地址已更新，请刷新后再保存');
      }
      await this.audit.record(
        userId,
        'service.address.probe.configure',
        'service-address',
        id,
        {
          revision,
          enabled: input.enabled,
          serverId,
          intervalSeconds: input.intervalSeconds,
          failureThreshold: input.failureThreshold,
          certificateWarningDays: input.certificateWarningDays,
        },
        tx,
      );
      return configuration(await address(tx, id));
    });
  }

  async history(id: string, page: number) {
    const db = this.database.db;
    await address(db, id);
    const q = db.selectFrom('address_probe_samples').where('address_id', '=', id);
    const pageSize = 20;
    const [rows, count] = await Promise.all([
      q
        .select('sample_json')
        .orderBy('checked_at', 'desc')
        .orderBy('id', 'desc')
        .limit(pageSize)
        .offset((page - 1) * pageSize)
        .execute(),
      q.select((eb) => eb.fn.countAll<number>().as('n')).executeTakeFirstOrThrow(),
    ]);
    return {
      page,
      pageSize,
      total: Number(count.n),
      items: rows.map((r) => JSON.parse(r.sample_json) as AddressProbeSummary),
    };
  }

  private nextPruneCheck = 0;

  private async prune(now: number) {
    if (this.nextPruneCheck > now) return;
    const db = this.database.db;
    const timer = await db
      .selectFrom('address_probe_guard')
      .select('next_prune_at')
      .where('id', '=', 1)
      .executeTakeFirstOrThrow();
    let next = timer.next_prune_at;
    if (next <= now) {
      next = await db.transaction().execute(async (tx) => {
        const later = now + 60_000;
        const owned = await tx
          .updateTable('address_probe_guard')
          .where('id', '=', 1)
          .where('next_prune_at', '<=', now)
          .set({ next_prune_at: later })
          .executeTakeFirst();
        if (owned.numUpdatedRows !== 1n) return now + 5_000;
        const expired = tx
          .selectFrom('address_probe_samples')
          .select('id')
          .where('checked_at', '<', now - 30 * 86400_000)
          .orderBy('checked_at')
          .orderBy('id')
          .limit(500);
        const removed = await tx
          .deleteFrom('address_probe_samples')
          .where('id', 'in', expired)
          .executeTakeFirst();
        if (removed.numDeletedRows !== 500n) return later;
        await tx
          .updateTable('address_probe_guard')
          .where('id', '=', 1)
          .set({ next_prune_at: now + 5_000 })
          .execute();
        return now + 5_000;
      });
    }
    this.nextPruneCheck = next;
  }

  async claim(limit: number, now = Date.now()): Promise<ProbeJob[]> {
    await this.prune(now);
    if (limit < 1) return [];
    const due = (db: Kysely<Database>) =>
      addressQuery(db)
        .where('probe.enabled', '=', 1)
        .where('probe.next_at', '<=', now)
        .where('probe.lease_until', '<=', now);
    // A busy or idle scheduler does not take the shared write lock when there is no due work.
    if (!(await due(this.database.db).limit(1).executeTakeFirst())) return [];
    return this.database.db.transaction().execute(async (tx) => {
      await admission(tx);
      const slots = await tx
        .selectFrom('address_probe_slots')
        .selectAll()
        .orderBy('slot')
        .execute();
      const active = slots.filter((slot) => slot.lease_until > now);
      const busyAddresses = active.flatMap((s) => (s.address_id ? [s.address_id] : []));
      const busyLocations = active.flatMap((s) => (s.server_id ? [s.server_id] : []));
      const result: ProbeJob[] = [];
      for (const slot of slots.filter((s) => s.lease_until <= now).slice(0, limit)) {
        const row = await due(tx)
          .$if(!!busyAddresses.length, (q) => q.where('a.id', 'not in', busyAddresses))
          .$if(!!busyLocations.length, (q) =>
            q.where((eb) =>
              eb.or([
                eb('probe.server_id', 'is', null),
                eb('probe.server_id', 'not in', busyLocations),
              ]),
            ),
          )
          .orderBy('probe.next_at')
          .orderBy('a.id')
          .limit(1)
          .executeTakeFirst();
        if (!row) break;
        const lease = randomUUID(),
          until = now + 45_000;
        const updated = await tx
          .updateTable('address_probes')
          .set({ lease, lease_until: until })
          .where('address_id', '=', row.id)
          .where('revision', '=', row.revision!)
          .where('enabled', '=', 1)
          .where('lease_until', '<=', now)
          .executeTakeFirst();
        if (updated.numUpdatedRows !== 1n) continue;
        await tx
          .updateTable('address_probe_slots')
          .where('slot', '=', slot.slot)
          .set({
            address_id: row.id,
            server_id: row.serverId,
            lease,
            lease_until: until,
          })
          .execute();
        busyAddresses.push(row.id);
        if (row.serverId) busyLocations.push(row.serverId);
        result.push({
          addressId: row.id,
          revision: row.revision!,
          lease,
          url: resolvedAddress(row).url,
          serverId: row.serverId,
          target: row.serverId ? await authorizedTarget(tx, row.serverId) : null,
        });
      }
      return result;
    });
  }

  async authorize(job: ProbeJob) {
    const db = this.database.db;
    const row = await addressQuery(db).where('a.id', '=', job.addressId).executeTakeFirst();
    return (
      currentClaim(row, job, Date.now()) &&
      (!job.serverId || sameTarget(job.target, await authorizedTarget(db, job.serverId)))
    );
  }

  async complete(job: ProbeJob, observation: ProbeObservation, now = Date.now()): Promise<boolean> {
    return this.database.db.transaction().execute(async (tx) => {
      await admission(tx);
      await tx
        .updateTable('address_probe_slots')
        .set({ lease: null, lease_until: 0, address_id: null, server_id: null })
        .where('lease', '=', job.lease)
        .execute();
      const row = await byAddress(tx, job.addressId, this.database.client === 'postgres');
      if (!row || !currentClaim(row, job, now)) return false;
      const config = configuration(row);
      const prior = config.summary!;
      if (job.serverId && !sameTarget(job.target, await authorizedTarget(tx, job.serverId))) {
        observation = {
          status: 'UNKNOWN',
          category: 'LOCATION',
          httpStatus: null,
          latencyMs: null,
          certExpiresAt: null,
        };
      }
      const sample: AddressProbeSummary = {
        ...prior,
        ...observation,
        checkedAt: now,
        failureSince:
          observation.status === 'DOWN'
            ? (prior.failureSince ?? now)
            : observation.status === 'UNKNOWN'
              ? prior.failureSince
              : null,
        lastSuccessAt: observation.status === 'UP' ? now : prior.lastSuccessAt,
        certExpiresAt: URL.parse(job.url)?.protocol === 'https:' ? observation.certExpiresAt : null,
      };
      const json = JSON.stringify(sample);
      const written = await tx
        .updateTable('address_probes')
        .set({
          lease: null,
          lease_until: 0,
          next_at: now + config.intervalSeconds * 1000,
          current_json: json,
        })
        .where('address_id', '=', row.id)
        .where('revision', '=', job.revision)
        .where('enabled', '=', 1)
        .where('lease', '=', job.lease)
        .executeTakeFirst();
      if (written.numUpdatedRows !== 1n) return false;
      await tx
        .insertInto('address_probe_samples')
        .values({
          id: randomUUID(),
          address_id: row.id,
          revision: job.revision,
          checked_at: now,
          sample_json: json,
        })
        .execute();
      await recordAddressProbeAlerts(tx, {
        addressId: row.id,
        revision: job.revision,
        projectId: row.projectId,
        serviceId: row.serviceId,
        addressName: row.name,
        locationServerId: job.serverId,
        checkedAt: now,
        outcome:
          observation.status === 'UP'
            ? 'HEALTHY'
            : observation.status === 'DOWN'
              ? 'FAILED'
              : 'UNKNOWN',
        failureKind: observation.category,
        failureThreshold: config.failureThreshold,
        certificateWarningDays: config.certificateWarningDays,
        certificateExpiresAt: observation.category === 'TLS' ? null : sample.certExpiresAt,
        httpStatus: sample.httpStatus,
        locationName: config.locationName,
      });
      return true;
    });
  }
}
