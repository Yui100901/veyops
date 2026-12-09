import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Get,
  Injectable,
  Module,
  NotFoundException,
  Param,
  ParseUUIDPipe,
  Post,
  Query,
  Req,
} from '@nestjs/common';
import {
  ArrayMaxSize,
  ArrayMinSize,
  ArrayUnique,
  IsArray,
  IsOptional,
  IsUUID,
  ValidateIf,
} from 'class-validator';
import { randomUUID } from 'node:crypto';
import type { Insertable } from 'kysely';
import type { Database } from '../../core/database/schema';
import { DatabaseService } from '../../core/database/database.service';
import { SshService, type SshTarget } from '../../infrastructure/ssh/ssh.service';
import { AuditService } from '../audit/audit.service';
import { Roles } from '../auth/auth.decorators';
import type { AuthRequest } from '../auth/auth.guard';
import { storedDeploymentSelection } from '../deployment-targets/deployment-selection';
import { graphUnscopedArtifactServiceSlug } from '../pipelines/delivery-execution-profile';
import { resolveDeliveryTargets } from '../pipelines/delivery-targets';
import { operationProjectId } from '../projects/project-guards';
import { SystemSettingsService } from '../system/system-settings.service';
import { releaseLocation, serviceDeliveryHeads } from './service-delivery-status';
import { loadStandaloneEvidence } from './standalone-version-evidence';
import {
  expectedReleaseVersion,
  observeReleaseVersion,
  type ReleaseVersionObservation,
  type ReleaseVersionInput,
} from './release-version-observation';

class EnvironmentQuery {
  @IsOptional() @IsUUID() environmentId?: string;
}
class CreateVersionCheck {
  @IsUUID() environmentId!: string;
  @ValidateIf((_dto, value) => value !== undefined)
  @IsArray()
  @ArrayUnique()
  @ArrayMinSize(1)
  @ArrayMaxSize(100)
  @IsUUID(undefined, { each: true })
  serverIds?: string[];
}
type Head = Awaited<ReturnType<typeof serviceDeliveryHeads>>[number];
type Result = ReleaseVersionObservation['status'] | 'NO_EXPECTED';
type Location = Omit<ReleaseVersionObservation, 'status'> & {
  status: Result;
  scopeKey: string;
  location: string | null;
  expectedRecordId: string | null;
  releaseVersion: string | null;
  releaseTaskId: string | null;
  checkedAt: number;
  previous?: { actual: string; checkedAt: number };
};
type TargetResult = { serverId: string; serverName: string; status: Result; locations: Location[] };
type Counts = Record<Result, number>;
type Identity = SshTarget & { credentialNonce: string };
type Release = ReleaseVersionInput & {
  id: string;
  serverId: string | null;
  releaseVersion: string | null;
};
const maxLiveChecks = 6;
const emptyCounts = (): Counts => ({ MATCH: 0, DRIFT: 0, UNKNOWN: 0, NO_EXPECTED: 0 });
function hostStatus(locations: Location[]): Result {
  if (locations.some((l) => l.status === 'DRIFT')) return 'DRIFT';
  if (locations.every((l) => l.status === 'NO_EXPECTED')) return 'NO_EXPECTED';
  return locations.every((l) => l.status === 'MATCH') ? 'MATCH' : 'UNKNOWN';
}
function key(serverId: string, scopeKey: string) {
  return JSON.stringify([serverId, scopeKey]);
}
function sameIdentity(a: Identity, b: Identity | undefined) {
  return (
    b &&
    a.host === b.host &&
    a.port === b.port &&
    a.username === b.username &&
    a.credentialId === b.credentialId &&
    a.credentialNonce === b.credentialNonce &&
    a.hostKeyFingerprint === b.hostKeyFingerprint
  );
}
function summary(row: {
  id: string;
  environment_id: string;
  created_at: number;
  finished_at: number;
  counts_json: string;
}) {
  return {
    id: row.id,
    environmentId: row.environment_id,
    createdAt: row.created_at,
    finishedAt: row.finished_at,
    counts: JSON.parse(row.counts_json) as Counts,
  };
}

@Injectable()
export class VersionChecksService {
  private readonly running = new Set<string>();
  private activeConnections = 0;
  private readonly waiting: (() => void)[] = [];
  constructor(
    private readonly database: DatabaseService,
    private readonly ssh: SshService,
    private readonly audit: AuditService,
    private readonly settings: SystemSettingsService,
  ) {}
  private async observe(target: Identity, release: Release) {
    if (this.activeConnections < maxLiveChecks) this.activeConnections++;
    else await new Promise<void>((resolve) => this.waiting.push(resolve));
    try {
      return await observeReleaseVersion(this.ssh, target, release, AbortSignal.timeout(18000));
    } finally {
      const next = this.waiting.shift();
      if (next) next();
      else this.activeConnections--;
    }
  }
  private async assertService(projectId: string, serviceId: string) {
    const row = await this.database.db
      .selectFrom('services as s')
      .innerJoin('projects as p', 'p.id', 's.project_id')
      .select('s.id')
      .where('s.id', '=', serviceId)
      .where('p.id', '=', projectId)
      .where('s.slug', '!=', graphUnscopedArtifactServiceSlug)
      .where('p.id', '!=', operationProjectId)
      .where('s.archived_at', 'is', null)
      .where('p.deleted_at', 'is', null)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('项目服务不存在或已归档');
  }
  private async scope(projectId: string, serviceId: string, requested?: string) {
    const db = this.database.db;
    await this.assertService(projectId, serviceId);
    const environments = await db
      .selectFrom('environments as e')
      .select(['e.id', 'e.name', 'e.default_target_selection_json'])
      .select((eb) =>
        eb
          .or([
            eb.exists(
              eb
                .selectFrom('deployment_records')
                .select('id')
                .whereRef('environment_id', '=', 'e.id')
                .where('service_id', '=', serviceId),
            ),
            eb.exists(
              eb
                .selectFrom('service_environment_configs')
                .select('id')
                .whereRef('environment_id', '=', 'e.id')
                .where('service_id', '=', serviceId),
            ),
          ])
          .as('used'),
      )
      .where('e.project_id', '=', projectId)
      .where('e.archived_at', 'is', null)
      .orderBy('used', 'desc')
      .orderBy('e.name')
      .orderBy('e.id')
      .execute();
    const environment = requested
      ? environments.find((item) => item.id === requested)
      : environments[0];
    if (requested && !environment) throw new NotFoundException('项目环境不存在或已归档');
    const choices = environments.map(({ id, name }) => ({ id, name }));
    if (!environment) return { environments: choices, environmentId: null, targets: [], heads: [] };
    const [heads, config] = await Promise.all([
      serviceDeliveryHeads(db, [serviceId], undefined, environment.id),
      db
        .selectFrom('service_environment_configs')
        .select(['target_selection_json', 'target_id'])
        .where('service_id', '=', serviceId)
        .where('environment_id', '=', environment.id)
        .executeTakeFirst(),
    ]);
    const resolved = resolveDeliveryTargets(
      'RELEASE',
      {},
      {
        environment: storedDeploymentSelection(environment.default_target_selection_json),
        service: storedDeploymentSelection(config?.target_selection_json),
        legacyTargetId: config?.target_id,
        parallel: 1,
      },
    );
    // Explicit assignments define the current fleet, including an intentionally empty group.
    // Graph-only services without a saved assignment fall back to their recorded locations.
    const ids = new Set(
      resolved.selection || resolved.legacyId
        ? (resolved.selection?.serverIds ?? [])
        : heads.map((h) => h.serverId),
    );
    if (resolved.legacyId) {
      for (const row of await db
        .selectFrom('deployment_target_servers')
        .select('server_id')
        .where('target_id', '=', resolved.legacyId)
        .execute())
        ids.add(row.server_id);
    } else if (resolved.selection?.groupIds.length) {
      for (const row of await db
        .selectFrom('server_group_members as m')
        .innerJoin('servers as s', 's.id', 'm.server_id')
        .select('m.server_id')
        .where('m.group_id', 'in', resolved.selection.groupIds)
        .where('s.is_active', '=', 1)
        .distinct()
        .execute())
        ids.add(row.server_id);
    }
    const names = heads.reduce(
      (m, h) => m.set(h.serverId, h.serverName ?? h.serverId),
      new Map<string, string>(),
    );
    if (ids.size)
      for (const row of await db
        .selectFrom('servers')
        .select(['id', 'name'])
        .where('id', 'in', [...ids])
        .execute())
        names.set(row.id, row.name);
    const targets = [...ids]
      .map((serverId) => ({ serverId, serverName: names.get(serverId) ?? serverId }))
      .sort(
        (a, b) => a.serverName.localeCompare(b.serverName) || a.serverId.localeCompare(b.serverId),
      );
    return { environments: choices, environmentId: environment.id, targets, heads };
  }

  async index(projectId: string, serviceId: string, requested?: string) {
    const { environments, environmentId, targets } = await this.scope(
      projectId,
      serviceId,
      requested,
    );
    const db = this.database.db;
    const rows = environmentId
      ? await db
          .selectFrom('service_version_reports')
          .select(['id', 'environment_id', 'counts_json', 'created_at', 'finished_at'])
          .where('service_id', '=', serviceId)
          .where('environment_id', '=', environmentId)
          .orderBy('created_at', 'desc')
          .orderBy('id', 'desc')
          .limit(20)
          .execute()
      : [];
    const reports = rows.map(summary);
    const latest = reports[0] ? await this.read(serviceId, reports[0].id) : null;
    return { environments, environmentId, targets, reports, latest };
  }
  private async read(serviceId: string, reportId: string) {
    const row = await this.database.db
      .selectFrom('service_version_reports')
      .selectAll()
      .where('service_id', '=', serviceId)
      .where('id', '=', reportId)
      .executeTakeFirst();
    if (!row) throw new NotFoundException('找不到这次实机版本核对');
    return { ...summary(row), targets: JSON.parse(row.targets_json) as TargetResult[] };
  }
  async detail(projectId: string, serviceId: string, reportId: string) {
    await this.assertService(projectId, serviceId);
    return this.read(serviceId, reportId);
  }
  private async identities(ids: string[]) {
    const rows = await this.database.db
      .selectFrom('servers as s')
      .innerJoin('credentials as c', 'c.id', 's.credential_id')
      .select([
        's.id',
        's.name',
        's.host',
        's.port',
        's.username',
        's.credential_id as credentialId',
        's.host_key_fingerprint as hostKeyFingerprint',
        'c.nonce as credentialNonce',
      ])
      .where('s.id', 'in', ids)
      .where('s.is_active', '=', 1)
      .where('s.host_key_fingerprint', 'is not', null)
      .where('c.status', '=', 'ACTIVE')
      .where('c.type', 'in', ['SSH_PASSWORD', 'SSH_KEY'])
      .execute();
    return new Map(rows.map((row) => [row.id, row]));
  }
  async create(projectId: string, serviceId: string, input: CreateVersionCheck, userId: string) {
    const lock = JSON.stringify([projectId, serviceId, input.environmentId]);
    if (this.running.has(lock)) throw new ConflictException('该服务环境正在核对实机版本');
    this.running.add(lock);
    try {
      return await this.collect(projectId, serviceId, input, userId);
    } finally {
      this.running.delete(lock);
    }
  }
  private async collect(
    projectId: string,
    serviceId: string,
    input: CreateVersionCheck,
    userId: string,
  ) {
    const { environmentId } = input;
    const createdAt = Date.now(),
      id = randomUUID(),
      db = this.database.db;
    const scope = await this.scope(projectId, serviceId, environmentId);
    const selected = input.serverIds ? new Set(input.serverIds) : undefined;
    const targets = selected
      ? scope.targets.filter((t) => selected.has(t.serverId))
      : scope.targets;
    if (selected && targets.length !== selected.size)
      throw new BadRequestException('所选服务器不属于该服务环境的部署目标');
    if (!targets.length || targets.length > 100)
      throw new BadRequestException('请选择 1–100 台部署目标');
    const ids = targets.map((t) => t.serverId);
    const assigned = new Set(ids);
    const heads = scope.heads.filter((h) => assigned.has(h.serverId));
    const recordIds = heads.flatMap((h) =>
      h.current?.deploymentRecordId ? [h.current.deploymentRecordId] : [],
    );
    const [releaseRows, identities, limits, standalone] = await Promise.all([
      recordIds.length
        ? db
            .selectFrom('deployment_records')
            .select([
              'id',
              'server_id as serverId',
              'deploy_path as deployPath',
              'release_version as releaseVersion',
              'release_snapshot_json as snapshotJson',
              'compose_release_json as composeJson',
            ])
            .where('id', 'in', recordIds)
            .where('service_id', '=', serviceId)
            .where('environment_id', '=', environmentId)
            .execute()
        : [],
      this.identities(ids),
      this.settings.get(projectId),
      loadStandaloneEvidence(db, projectId, serviceId, recordIds),
    ]);
    const releases = new Map(
      releaseRows.map((r) => [
        r.id,
        { ...r, projectId, serviceId, environmentId, standalone: standalone.get(r.id) },
      ]),
    );
    const results: TargetResult[] = [];
    const pending = targets.values();
    // Every operation is read-only. Different hosts can start together; locations on one host share a worker.
    const worker = async () => {
      for (const target of pending) {
        const locations: Location[] = [];
        const subset = heads.filter((h) => h.serverId === target.serverId);
        for (const head of subset.length ? subset : [undefined]) {
          const release = head?.current?.deploymentRecordId
            ? releases.get(head.current.deploymentRecordId)
            : undefined;
          locations.push(
            await this.location(identities.get(target.serverId), head, release, environmentId),
          );
        }
        results.push({ ...target, status: hostStatus(locations), locations });
      }
    };
    await Promise.all(
      Array.from(
        { length: Math.min(targets.length, limits.defaultMaxParallelTargets, maxLiveChecks) },
        worker,
      ),
    );
    // Discard results collected against an SSH identity or expected deployment that changed mid-check.
    const [ending, currentHeads] = await Promise.all([
      this.identities(ids),
      serviceDeliveryHeads(db, [serviceId], ids, environmentId),
      this.assertService(projectId, serviceId),
    ]);
    const current = new Map(
      currentHeads.map((h) => [key(h.serverId, h.scopeKey), h.current?.deploymentRecordId ?? null]),
    );
    const initialScopes = new Set(heads.map((h) => key(h.serverId, h.scopeKey)));
    const hostsWithNewLocations = new Set(
      currentHeads
        .filter((h) => h.current && !initialScopes.has(key(h.serverId, h.scopeKey)))
        .map((h) => h.serverId),
    );
    const counts = emptyCounts();
    const byServer = new Map(results.map((t) => [t.serverId, t]));
    const ordered = ids.map((serverId) => byServer.get(serverId)!);
    for (const target of ordered) {
      const before = identities.get(target.serverId);
      for (const l of target.locations) {
        if (
          hostsWithNewLocations.has(target.serverId) ||
          (l.expectedRecordId && before && !sameIdentity(before, ending.get(target.serverId))) ||
          (current.get(key(target.serverId, l.scopeKey)) ?? null) !== l.expectedRecordId
        ) {
          Object.assign(l, {
            status: 'UNKNOWN',
            actual: null,
            replicas: undefined,
            reason: '核对期间部署记录或服务器连接身份已变化，请重新核对',
          });
        }
      }
      target.status = hostStatus(target.locations);
      counts[target.status]++;
    }
    const finishedAt = Date.now();
    await db.transaction().execute(async (tx) => {
      const previous = await tx
        .selectFrom('service_version_observations')
        .selectAll()
        .where('service_id', '=', serviceId)
        .where('environment_id', '=', environmentId)
        .where('server_id', 'in', ids)
        .execute();
      const known = new Map(previous.map((r) => [key(r.server_id, r.scope_key), r]));
      const readings: Insertable<Database['service_version_observations']>[] = [];
      for (const target of ordered) {
        for (const l of target.locations) {
          if (l.status === 'UNKNOWN') {
            const prior = known.get(key(target.serverId, l.scopeKey));
            if (prior && prior.checked_at <= l.checkedAt)
              l.previous = { actual: prior.actual, checkedAt: prior.checked_at };
          }
          if ((l.status === 'MATCH' || l.status === 'DRIFT') && l.actual) {
            readings.push({
              service_id: serviceId,
              environment_id: environmentId,
              server_id: target.serverId,
              scope_key: l.scopeKey,
              actual: l.actual,
              checked_at: l.checkedAt,
            });
          }
        }
      }
      // Keep individual statements bounded and let a late report preserve a newer reading.
      for (let i = 0; i < readings.length; i += 100) {
        await tx
          .insertInto('service_version_observations')
          .values(readings.slice(i, i + 100))
          .onConflict((c) =>
            c
              .columns(['service_id', 'environment_id', 'server_id', 'scope_key'])
              .doUpdateSet((eb) => ({
                actual: eb.ref('excluded.actual'),
                checked_at: eb.ref('excluded.checked_at'),
              }))
              .whereRef('service_version_observations.checked_at', '<', 'excluded.checked_at'),
          )
          .execute();
      }
      await tx
        .insertInto('service_version_reports')
        .values({
          id,
          service_id: serviceId,
          environment_id: environmentId,
          created_at: createdAt,
          finished_at: finishedAt,
          counts_json: JSON.stringify(counts),
          targets_json: JSON.stringify(ordered),
        })
        .execute();
      await this.audit.record(
        userId,
        'service.version.check',
        'service',
        serviceId,
        { projectId, environmentId, reportId: id, counts },
        tx,
      );
    });
    return { id, environmentId, createdAt, finishedAt, counts, targets: ordered };
  }
  private async location(
    target: Identity | undefined,
    head: Head | undefined,
    release: Release | undefined,
    environmentId: string,
  ): Promise<Location> {
    const base = {
      scopeKey: head?.scopeKey ?? environmentId,
      location: release?.deployPath ?? (head && releaseLocation(head.scopeKey).location) ?? null,
      expectedRecordId: head?.current?.deploymentRecordId ?? null,
      releaseTaskId: head?.current?.releaseTaskId ?? null,
      releaseVersion: release?.releaseVersion ?? null,
    };
    if (!release)
      return {
        ...base,
        status: 'NO_EXPECTED',
        reason: '该位置没有已激活的发布版本',
        expected: null,
        actual: null,
        checkedAt: Date.now(),
      };
    let observation: ReleaseVersionObservation;
    try {
      observation = target
        ? await this.observe(target, release)
        : {
            status: 'UNKNOWN',
            reason: '服务器已停用或缺少有效的 SSH 凭据及主机指纹',
            expected: expectedReleaseVersion(release),
            actual: null,
          };
    } catch {
      observation = {
        status: 'UNKNOWN',
        reason: '未能读取该位置的实机版本',
        expected: null,
        actual: null,
      };
    }
    return { ...base, ...observation, checkedAt: Date.now() };
  }
}

@Controller('projects/:projectId/services/:serviceId/version-checks')
class VersionChecksController {
  constructor(private readonly checks: VersionChecksService) {}
  @Get() index(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Query() q: EnvironmentQuery,
  ) {
    return this.checks.index(projectId, serviceId, q.environmentId);
  }
  @Get(':reportId') detail(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Param('reportId', ParseUUIDPipe) reportId: string,
  ) {
    return this.checks.detail(projectId, serviceId, reportId);
  }
  @Post() @Roles('ADMIN', 'OPERATOR') create(
    @Param('projectId', ParseUUIDPipe) projectId: string,
    @Param('serviceId', ParseUUIDPipe) serviceId: string,
    @Body() input: CreateVersionCheck,
    @Req() req: AuthRequest,
  ) {
    return this.checks.create(projectId, serviceId, input, req.user.id);
  }
}
@Module({ controllers: [VersionChecksController], providers: [VersionChecksService] })
export class VersionChecksModule {}
