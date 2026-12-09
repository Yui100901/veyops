import { BadRequestException, ConflictException, NotFoundException } from '@nestjs/common';
import type { Kysely, Selectable, Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { SshTarget } from '../../infrastructure/ssh/ssh.service';
import { graphUnscopedArtifactServiceSlug } from '../pipelines/delivery-execution-profile';
import { operationProjectId } from '../projects/project-guards';
import {
  normalizeScheduleTiming,
  upcomingTimes,
} from '../operation-schedules/operation-schedule-time';
import type {
  PgLocation,
  BackupVault,
  PhysicalCopy,
  MarkerCheck,
} from './postgres-protection-engine';
import type { PgEndpointInput, ProtectionInput } from './service-protection.dto';

export type Kind = 'BACKUP' | 'VERIFY' | 'CLEANUP';
export type Trigger = 'MANUAL' | 'SCHEDULED' | 'RETENTION';
export type Scope = { projectId: string; serviceId: string };
export type Copy = Selectable<Database['service_protection_copies']>;
export type Config = {
  source: PgLocation;
  storage: BackupVault;
  validation: PgLocation | null;
  check: MarkerCheck | null;
  cron: string | null;
  timeZone: string;
  retentionDays: number;
};
export type JobSnapshot = { config: Config; cleanupIds: string[]; trigger: Trigger };
export const cleanupBatchSize = 32;
export const day = 86_400_000;
export const runningStatuses = ['PENDING', 'RUNNING', 'CANCEL_REQUESTED'] as const;

export async function assertScope(db: Kysely<Database>, { projectId, serviceId }: Scope) {
  const row = await db
    .selectFrom('services as s')
    .innerJoin('projects as p', 'p.id', 's.project_id')
    .select('s.id')
    .where('s.id', '=', serviceId)
    .where('p.id', '=', projectId)
    .where('p.id', '!=', operationProjectId)
    .where('s.slug', '!=', graphUnscopedArtifactServiceSlug)
    .where('s.archived_at', 'is', null)
    .where('p.deleted_at', 'is', null)
    .executeTakeFirst();
  if (!row) throw new NotFoundException('项目服务不存在或已归档');
}
export async function lockServiceRow(tx: Transaction<Database>, scope: Scope) {
  await tx
    .updateTable('services')
    .set((e) => ({ updated_at: e.ref('updated_at') }))
    .where('id', '=', scope.serviceId)
    .where('project_id', '=', scope.projectId)
    .execute();
}
export async function lockScope(tx: Transaction<Database>, scope: Scope) {
  await lockServiceRow(tx, scope);
  await assertScope(tx, scope);
}
export async function hostIdentity(
  db: Kysely<Database>,
  id: string,
  automatic = false,
): Promise<SshTarget> {
  const s = await db
    .selectFrom('servers as s')
    .innerJoin('credentials as c', 'c.id', 's.credential_id')
    .select([
      's.id',
      's.name',
      's.host',
      's.port',
      's.username',
      's.host_key_fingerprint as hostKeyFingerprint',
      'c.id as credentialId',
      'c.nonce as credentialNonce',
    ])
    .where('s.id', '=', id)
    .where('s.is_active', '=', 1)
    .where('c.status', '=', 'ACTIVE')
    .where('c.type', 'in', ['SSH_PASSWORD', 'SSH_KEY'])
    .$if(automatic, (q) => q.whereRef('s.automatic_execution_credential_nonce', '=', 'c.nonce'))
    .executeTakeFirst();
  if (!s?.hostKeyFingerprint)
    throw new ConflictException('服务器未授权、凭据不可用或主机指纹待确认');
  return s;
}
export async function pgIdentity(db: Kysely<Database>, id: string) {
  const r = await db
    .selectFrom('credentials')
    .select('nonce')
    .where('id', '=', id)
    .where('type', '=', 'USERNAME_PASSWORD')
    .where('status', '=', 'ACTIVE')
    .executeTakeFirst();
  if (!r) throw new BadRequestException('请选择启用的用户名密码型数据库凭据');
  return r.nonce;
}
export function sameHost(a: SshTarget, b: SshTarget) {
  return (
    a.id === b.id ||
    (a.host.trim().toLowerCase() === b.host.trim().toLowerCase() && a.port === b.port)
  );
}
export function identityMatches(a: SshTarget, b: SshTarget) {
  return (
    a.id === b.id &&
    a.host === b.host &&
    a.port === b.port &&
    a.username === b.username &&
    a.hostKeyFingerprint === b.hostKeyFingerprint &&
    a.credentialId === b.credentialId &&
    a.credentialNonce === b.credentialNonce
  );
}
export function nextSchedule(cron: string | null, timeZone: string, now: number) {
  const timing = normalizeScheduleTiming(
    cron ? { type: 'CRON', cron, timeZone } : { type: 'INTERVAL', intervalSeconds: 60, timeZone },
  );
  return cron ? upcomingTimes(timing, now, now, 1)[0] : null;
}
export async function makeConfig(db: Kysely<Database>, body: ProtectionInput): Promise<Config> {
  async function endpoint(v: PgEndpointInput): Promise<PgLocation> {
    return {
      target: await hostIdentity(db, v.serverId),
      database: v.database,
      port: v.port,
      credentialId: v.credentialId,
      credentialNonce: await pgIdentity(db, v.credentialId),
    };
  }
  const source = await endpoint(body.source),
    storage = {
      target: await hostIdentity(db, body.storage.serverId),
      directory: body.storage.directory,
    };
  if (sameHost(source.target, storage.target))
    throw new BadRequestException('备份存放必须使用独立服务器');
  const validation = body.validation ? await endpoint(body.validation) : null;
  if (validation && sameHost(source.target, validation.target))
    throw new BadRequestException('恢复演练必须使用隔离服务器');
  if (body.check && (!validation || (body.check.column != null) !== (body.check.value != null)))
    throw new BadRequestException('请配置验证库，并同时填写标记列和值');
  if (body.cron)
    for (const t of [source.target, storage.target]) await hostIdentity(db, t.id, true);
  return {
    source,
    storage,
    validation,
    check: body.check ?? null,
    cron: body.cron ?? null,
    timeZone: body.timeZone,
    retentionDays: body.retentionDays,
  };
}
function endpointView(p: PgLocation, editable: boolean) {
  return {
    serverId: p.target.id,
    port: p.port,
    database: p.database,
    ...(editable && { credentialId: p.credentialId }),
  };
}
export function configView(
  row: Selectable<Database['service_protection_configs']>,
  editable: boolean,
) {
  const c = JSON.parse(row.config_json) as Config;
  return {
    revision: row.revision,
    source: endpointView(c.source, editable),
    storage: { serverId: c.storage.target.id, directory: c.storage.directory },
    validation: c.validation ? endpointView(c.validation, editable) : null,
    check: editable ? c.check : null,
    cron: c.cron,
    timeZone: c.timeZone,
    retentionDays: c.retentionDays,
    nextAt: row.next_at,
  };
}
export function copyView(row: Copy) {
  const p = JSON.parse(row.physical_json) as PhysicalCopy;
  return {
    id: row.id,
    taskId: row.task_id,
    createdAt: row.created_at,
    sourceServerId: row.source_server_id,
    sourceDatabase: row.source_database,
    storageServerId: row.storage_server_id,
    path: p.path,
    size: p.size,
    sha256: p.sha256,
    pinned: !!row.pinned,
    status: row.status,
    lastVerifiedAt: row.last_verified_at,
  };
}
export function jobsQuery(db: Kysely<Database>, serviceId: string) {
  return db
    .selectFrom('service_protection_jobs as j')
    .innerJoin('tasks as t', 't.id', 'j.task_id')
    .where('j.service_id', '=', serviceId);
}
export function jobsView(db: Kysely<Database>, serviceId: string) {
  return jobsQuery(db, serviceId).select([
    'j.task_id as taskId',
    'j.kind',
    't.status',
    'j.copy_id as copyId',
    'j.created_at as createdAt',
    't.finished_at as finishedAt',
    'j.error_code as errorCode',
    'j.verified_database as validationDatabase',
    'j.validation_server_id as validationServerId',
  ]);
}
export async function copyRow(db: Kysely<Database>, serviceId: string, id: string) {
  const row = await db
    .selectFrom('service_protection_copies')
    .selectAll()
    .where('service_id', '=', serviceId)
    .where('id', '=', id)
    .executeTakeFirst();
  if (!row) throw new NotFoundException('没有该服务的备份副本');
  return row;
}
export function originalVault(copy: Copy, current: BackupVault): BackupVault {
  const saved = JSON.parse(copy.vault_json) as BackupVault;
  // Use the approved login for this enrolled host, even when future dumps moved
  // to another directory. Existing copies retain their recorded storage path.
  return saved.target.id === current.target.id &&
    saved.target.hostKeyFingerprint === current.target.hostKeyFingerprint
    ? { target: current.target, directory: saved.directory }
    : saved;
}
export function latestSuccessfulCopy(db: Kysely<Database>, serviceId: string) {
  return db
    .selectFrom('service_protection_copies as c')
    .innerJoin('tasks as t', 't.id', 'c.task_id')
    .where('c.service_id', '=', serviceId)
    .where('c.status', '=', 'AVAILABLE')
    .where('t.status', '=', 'SUCCESS')
    .orderBy('c.created_at', 'desc')
    .orderBy('c.id', 'desc')
    .limit(1);
}
export async function removable(
  db: Kysely<Database>,
  serviceId: string,
  retentionDays: number,
  now: number,
  ids?: string[],
) {
  if (ids && ids.length === 0) return [];
  const base = db
    .selectFrom('service_protection_copies')
    .where('service_id', '=', serviceId)
    .where('status', '=', 'AVAILABLE');
  const latest = await latestSuccessfulCopy(db, serviceId).select('c.id').executeTakeFirst();
  const verified = await base
    .select('id')
    .where('last_verified_at', 'is not', null)
    .orderBy('last_verified_at', 'desc')
    .orderBy('id', 'desc')
    .limit(1)
    .executeTakeFirst();
  const protect = [latest?.id, verified?.id].filter((id): id is string => !!id);
  return (
    db
      .selectFrom('service_protection_copies as c')
      .leftJoin('service_protection_jobs as attempt', 'attempt.task_id', 'c.delete_task_id')
      .selectAll('c')
      .where('c.service_id', '=', serviceId)
      .where('c.status', 'in', ['AVAILABLE', 'DELETING'])
      .where('c.pinned', '=', 0)
      .where('c.created_at', '<=', now - retentionDays * day)
      .$if(!!ids, (q) => q.where('c.id', 'in', ids!))
      .$if(!!protect.length, (q) => q.where('c.id', 'not in', protect))
      .where((eb) =>
        eb.not(
          eb.exists(
            eb
              .selectFrom('service_protection_jobs as v')
              .innerJoin('tasks as t', 't.id', 'v.task_id')
              .select('v.task_id')
              .whereRef('v.copy_id', '=', 'c.id')
              .where('v.kind', '=', 'VERIFY')
              .where('t.status', 'in', runningStatuses),
          ),
        ),
      )
      // First give unattempted copies a turn, then retry the oldest failures.
      .orderBy((eb) => eb.fn.coalesce('attempt.created_at', eb.val(0)))
      .orderBy('c.status')
      .orderBy('c.created_at')
      .orderBy('c.id')
      .limit(cleanupBatchSize)
      .execute()
  );
}
