import { goOwnsWorkerModule } from '../../core/config';
import { dockerDiagnostic } from '../../infrastructure/docker/diagnostics';
import {
  BadRequestException,
  Injectable,
  Logger,
  NotFoundException,
  OnApplicationBootstrap,
  OnModuleDestroy,
  type MessageEvent,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { sql, type Selectable, type Transaction } from 'kysely';
import {
  EMPTY,
  Subject,
  catchError,
  concat,
  exhaustMap,
  filter,
  fromEvent,
  map,
  merge,
  of,
  takeUntil,
  timer,
} from 'rxjs';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { SshService } from '../../infrastructure/ssh/ssh.service';
import { ServersService } from '../servers/servers.service';
import { CredentialsService } from '../credentials/credentials.service';
import { AuditService } from '../audit/audit.service';
import {
  HostLogReader,
  LogSourceUnavailable,
  retentionDays,
  maxEntriesPerSource,
} from './host-log-reader';
import { ServiceSampleQueue, type SampleTarget } from './service-sample-queue';

type Source = Selectable<Database['service_log_sources']>;
export interface ServiceLogQuery {
  serverId?: string;
  sourceId?: string;
  instance?: string;
  q?: string;
  from?: number;
  to?: number;
  before?: string;
  limit?: number;
}
function present(row: Source & { serverName: string }) {
  const status = !row.enabled
    ? 'DISABLED'
    : Number(row.lease_until) > Date.now()
      ? 'COLLECTING'
      : row.error
        ? 'ERROR'
        : row.succeeded_at
          ? 'OK'
          : 'PENDING';
  return {
    id: row.id,
    serverId: row.server_id,
    serverName: row.serverName,
    type: row.type,
    selector: JSON.parse(row.selector_json),
    removed: row.removed_at !== null,
    enabled: Boolean(row.enabled),
    status,
    lastAttemptAt: row.attempted_at === null ? null : Number(row.attempted_at),
    lastSuccessAt: row.succeeded_at === null ? null : Number(row.succeeded_at),
    error: row.error,
  };
}
@Injectable()
export class ServiceLogsService implements OnApplicationBootstrap, OnModuleDestroy {
  private readonly logger = new Logger('ServiceLogs');
  private readonly shutdown = new AbortController();
  private readonly queue = new ServiceSampleQueue(
    2,
    (cutoff, busyHosts, limit) => this.due(cutoff, busyHosts, limit),
    (target, manual) => this.sample(target, manual),
  );
  private readonly changed = new Subject<string>();
  private timer?: NodeJS.Timeout;
  private pruning?: Promise<void>;
  private pruneAt = 0;
  constructor(
    private readonly store: DatabaseService,
    private readonly ssh: SshService,
    private readonly servers: ServersService,
    private readonly credentials: CredentialsService,
    private readonly audit: AuditService,
  ) {}
  onApplicationBootstrap() {
    if (process.env.WORKER_ENABLED !== 'false') this.start();
  }
  start() {
    if (this.timer || this.shutdown.signal.aborted || goOwnsWorkerModule('service-log-collector'))
      return;
    const warn = () => this.logger.warn('服务日志采集调度失败，下轮将重试');
    const schedule = async () => {
      if (this.pruning) return;
      await this.pruneIfDue();
      this.queue.schedule(warn);
    };
    this.timer = setInterval(() => void schedule().catch(warn), 5000);
    this.timer.unref();
  }
  async onModuleDestroy() {
    clearInterval(this.timer);
    this.shutdown.abort();
    this.changed.complete();
    await Promise.allSettled([this.pruning, this.queue.close()]);
  }
  private scope(projectId: string, serviceId: string) {
    return this.store.db
      .selectFrom('services as s')
      .innerJoin('projects as p', 'p.id', 's.project_id')
      .select('s.runtime_name as runtimeName')
      .where('s.id', '=', serviceId)
      .where('p.id', '=', projectId)
      .where('s.archived_at', 'is', null)
      .where('p.deleted_at', 'is', null);
  }
  async requireService(projectId: string | null, serviceId: string) {
    if (projectId === null) {
      const monitor = await this.store.db
        .selectFrom('service_monitors as m')
        .leftJoin('services as s', 's.id', 'm.service_id')
        .leftJoin('projects as p', 'p.id', 'm.project_id')
        .select('m.runtime_name as runtimeName')
        .where('m.id', '=', serviceId)
        .where('s.archived_at', 'is', null)
        .where('p.deleted_at', 'is', null)
        .executeTakeFirst();
      if (monitor) return monitor;
      const pending = await this.store.db
        .selectFrom('services as s')
        .innerJoin('projects as p', 'p.id', 's.project_id')
        .select('s.runtime_name as runtimeName')
        .where('s.id', '=', serviceId)
        .where('s.archived_at', 'is', null)
        .where('p.deleted_at', 'is', null)
        .executeTakeFirst();
      if (pending) return pending;
      throw new NotFoundException('监控资源不存在或已归档');
    }
    const service = await this.scope(projectId, serviceId).executeTakeFirst();
    if (!service) throw new NotFoundException('项目服务不存在或已归档');
    return service;
  }
  private sources(projectId: string | null, serviceId: string) {
    return this.store.db
      .selectFrom('service_log_sources as source')
      .innerJoin('servers as host', 'source.server_id', 'host.id')
      .selectAll('source')
      .select('host.name as serverName')
      .where('source.monitor_id', '=', serviceId)
      .$if(projectId !== null, (q) => q.where('source.project_id', '=', projectId!))
      .orderBy('host.name')
      .orderBy('source.type');
  }
  async list(projectId: string | null, serviceId: string) {
    await this.requireService(projectId, serviceId);
    return {
      items: (await this.sources(projectId, serviceId).execute()).map(present),
      retentionDays,
      maxEntriesPerSource,
    };
  }
  async entries(projectId: string | null, serviceId: string, query: ServiceLogQuery) {
    if (query.from !== undefined && query.to !== undefined && query.from > query.to)
      throw new BadRequestException('开始时间晚于结束时间');
    await this.requireService(projectId, serviceId);
    let rows = this.store.db
      .selectFrom('service_log_entries as log')
      .innerJoin('service_log_sources as source', 'source.id', 'log.source_id')
      .innerJoin('servers as host', 'host.id', 'source.server_id')
      .select([
        'log.id',
        'source.project_id as projectId',
        'source.service_id as serviceId',
        'source.id as sourceId',
        'source.monitor_id as monitorId',
        'host.id as serverId',
        'host.name as serverName',
        'source.type',
        'log.instance_id as instance',
        'log.instance_name as instanceName',
        'log.at',
        'log.stream',
        'log.message',
      ])
      .where('source.monitor_id', '=', serviceId)
      .$if(projectId !== null, (q) => q.where('source.project_id', '=', projectId!))
      .where('log.at', '>=', Math.max(query.from ?? 0, Date.now() - retentionDays * 86400000));
    if (query.serverId) rows = rows.where('host.id', '=', query.serverId);
    if (query.sourceId) rows = rows.where('source.id', '=', query.sourceId);
    if (query.instance) rows = rows.where('log.instance_id', '=', query.instance);
    if (query.q?.trim()) {
      const pattern = '%' + query.q.trim().replace(/[!%_]/g, '!$&') + '%';
      rows = rows.where(sql<boolean>`lower(log.message) like lower(${pattern}) escape '!'`);
    }
    if (query.to !== undefined) rows = rows.where('log.at', '<=', query.to);
    if (query.before) {
      const cursor = /^(\d{1,16})\.([a-f0-9]{64})$/.exec(query.before);
      if (!cursor || !Number.isSafeInteger(Number(cursor[1])))
        throw new BadRequestException('日志翻页游标无效');
      const at = Number(cursor[1]),
        id = cursor[2]!;
      rows = rows.where((eb) =>
        eb.or([eb('log.at', '<', at), eb.and([eb('log.at', '=', at), eb('log.id', '<', id)])]),
      );
    }
    const limit = query.limit ?? 100;
    const found = await rows
      .orderBy('log.at', 'desc')
      .orderBy('log.id', 'desc')
      .limit(limit + 1)
      .execute();
    const items = found.slice(0, limit).map((r) => ({ ...r, at: Number(r.at) }));
    const last = items.at(-1);
    return {
      items,
      nextCursor: found.length > limit && last ? String(last.at) + '.' + last.id : null,
    };
  }
  async stream(
    projectId: string | null,
    serviceId: string,
    query: ServiceLogQuery,
    authorize: () => Promise<void>,
  ) {
    const window = { ...query, limit: query.limit ?? 50 };
    let last = JSON.stringify(await this.entries(projectId, serviceId, window));
    // Other API/worker processes may ingest entries without notifying this process.
    const updates = merge(
      this.changed.pipe(filter((id) => id === serviceId)),
      timer(15_000, 15_000),
    ).pipe(
      exhaustMap(async () => {
        await authorize();
        return JSON.stringify(await this.entries(projectId, serviceId, window));
      }),
      map((data): MessageEvent => {
        if (data === last) return { type: 'heartbeat', data: '{}' };
        last = data;
        return { data };
      }),
      // Close on revoked access or a failed read. EventSource reconnects through the guard.
      catchError(() => EMPTY),
    );
    return concat(of<MessageEvent>({ data: last }), updates).pipe(
      takeUntil(fromEvent(this.shutdown.signal, 'abort')),
    );
  }
  async refresh(
    projectId: string | null,
    serviceId: string,
    ids: string[] | undefined,
    userId: string,
  ) {
    await this.requireService(projectId, serviceId);
    let selected = this.sources(projectId, serviceId).where('source.enabled', '=', 1);
    if (ids) selected = selected.where('source.id', 'in', ids);
    const enabled = await selected.execute();
    if (ids && enabled.length !== ids.length)
      throw new BadRequestException('只能刷新此服务已启用的日志源');
    if (enabled.length)
      await this.store.db
        .updateTable('service_log_sources')
        .set({ next_at: Date.now() })
        .where(
          'id',
          'in',
          enabled.map((s) => s.id),
        )
        .execute();
    await this.audit.record(
      userId,
      'service.logs.refresh',
      projectId ? 'service' : 'service_monitor',
      serviceId,
      {
        projectId,
        sourceIds: enabled.map((s) => s.id),
      },
    );
    await this.queue.refresh(enabled.map((row) => ({ id: row.id, serverId: row.server_id })));
    return this.list(projectId, serviceId);
  }
  async tick() {
    if (this.shutdown.signal.aborted) return;
    await this.pruneIfDue();
    await this.queue.tick();
  }
  private pruneIfDue() {
    const now = Date.now();
    if (now < this.pruneAt) return;
    return (this.pruning ??= this.prune(now).finally(() => {
      this.pruning = undefined;
    }));
  }
  private async prune(now: number) {
    await this.store.db
      .deleteFrom('service_log_entries')
      .where('at', '<', now - retentionDays * 86400000)
      .execute();
    await this.store.db
      .deleteFrom('service_log_streams')
      .where('updated_at', '<', now - retentionDays * 86400000)
      .execute();
    this.pruneAt = now + 60000;
  }
  private due(now: number, busyHosts: readonly string[], limit: number) {
    return this.store.db
      .selectFrom('service_log_sources as src')
      .innerJoin('servers as h', 'h.id', 'src.server_id')
      .leftJoin('services as s', 's.id', 'src.service_id')
      .leftJoin('projects as p', 'p.id', 'src.project_id')
      .select(['src.id', 'src.server_id as serverId'])
      .$if(busyHosts.length > 0, (q) => q.where('src.server_id', 'not in', busyHosts))
      .where('src.removed_at', 'is', null)
      .where('src.enabled', '=', 1)
      .where('h.is_active', '=', 1)
      .where('s.archived_at', 'is', null)
      .where('p.deleted_at', 'is', null)
      .where('src.next_at', '<=', now)
      .where('src.lease_until', '<=', now)
      .orderBy('src.next_at')
      .orderBy('src.id')
      .limit(limit)
      .execute();
  }
  async redactionValues(
    projectId: string | null,
    serviceId: string | null,
    hostId?: string | null,
  ) {
    if (!projectId || !serviceId)
      return hostId ? Object.values(await this.credentials.decrypt(hostId)) : [];
    const db = this.store.db;
    const refs = await db
      .selectFrom('project_variables')
      .select('credential_id')
      .where('project_id', '=', projectId)
      .union(
        db
          .selectFrom('project_environment_set_variables as v')
          .innerJoin('project_environment_sets as e', 'e.id', 'v.environment_set_id')
          .select('v.credential_id')
          .where('e.project_id', '=', projectId),
      )
      .union(
        db
          .selectFrom('environment_variables as v')
          .innerJoin('environments as e', 'e.id', 'v.environment_id')
          .select('v.credential_id')
          .where('e.project_id', '=', projectId),
      )
      .union(
        db
          .selectFrom('service_environment_variables')
          .select('credential_id')
          .where('service_id', '=', serviceId),
      )
      .execute();
    const ids = new Set(
      [...refs.map((r) => r.credential_id), hostId].filter((id): id is string => !!id),
    );
    const secrets: string[] = [];
    for (const id of ids) secrets.push(...Object.values(await this.credentials.decrypt(id)));
    return secrets;
  }
  private async lockActive(tx: Transaction<Database>, source: Source, lease: string) {
    return tx
      .updateTable('service_log_sources')
      .set({ lease })
      .where('id', '=', source.id)
      .where('lease', '=', lease)
      .where('lease_until', '>', Date.now())
      .where('enabled', '=', 1)
      .where((eb) =>
        eb.exists(
          eb
            .selectFrom('service_monitors as m')
            .leftJoin('services as s', 's.id', 'm.service_id')
            .leftJoin('projects as p', 'p.id', 'm.project_id')
            .innerJoin('servers as h', (join) => join.on('h.id', '=', source.server_id))
            .select('m.id')
            .where('m.id', '=', source.monitor_id)
            .where('s.archived_at', 'is', null)
            .where('p.deleted_at', 'is', null)
            .where('h.is_active', '=', 1),
        ),
      )
      .returning('id')
      .executeTakeFirst();
  }
  private async sample({ id, serverId }: SampleTarget, manual: boolean) {
    const now = Date.now(),
      lease = randomUUID(),
      db = this.store.db;
    const source = await db
      .updateTable('service_log_sources')
      .set({ lease, lease_until: now + 60000, attempted_at: now })
      .where('id', '=', id)
      .where('enabled', '=', 1)
      .where('server_id', '=', serverId)
      .where('removed_at', 'is', null)
      .where('lease_until', '<=', now)
      .$if(!manual, (q) => q.where('next_at', '<=', now))
      .returningAll()
      .executeTakeFirst();
    if (!source) return;
    const signal = AbortSignal.any([this.shutdown.signal, AbortSignal.timeout(45000)]);
    let more = false,
      failure = '';
    try {
      const { runtimeName } = await this.requireService(source.project_id, source.monitor_id);
      const target = await this.servers.get(source.server_id);
      const values = await this.redactionValues(
        source.project_id,
        source.service_id,
        target.credentialId,
      );
      const reader = new HostLogReader(
        this.ssh,
        target,
        runtimeName,
        values,
        signal,
        JSON.parse(source.selector_json),
      );
      const instances = await reader.instances(source.type);
      for (const instance of instances) {
        try {
          const stored = await db
            .selectFrom('service_log_streams')
            .select('cursor')
            .where('source_id', '=', id)
            .where('instance_id', '=', instance.id)
            .executeTakeFirst();
          const page = await reader.read(source, instance, stored?.cursor);
          if (page.notice) failure = page.notice;
          more ||= page.more;
          const valid = await db.transaction().execute(async (tx) => {
            if (!(await this.lockActive(tx, source, lease))) return false;
            for (let i = 0; i < page.entries.length; i += 50)
              await tx
                .insertInto('service_log_entries')
                .values(page.entries.slice(i, i + 50))
                .onConflict((c) => c.column('id').doNothing())
                .execute();
            if (page.cursor)
              await tx
                .insertInto('service_log_streams')
                .values({
                  source_id: id,
                  instance_id: instance.id,
                  cursor: page.cursor,
                  updated_at: Date.now(),
                })
                .onConflict((c) =>
                  c
                    .columns(['source_id', 'instance_id'])
                    .doUpdateSet({ cursor: page.cursor!, updated_at: Date.now() }),
                )
                .execute();
            return true;
          });
          if (!valid) return;
          if (page.entries.length) this.changed.next(source.monitor_id);
        } catch (error) {
          if (signal.aborted) throw error;
          failure =
            error instanceof LogSourceUnavailable
              ? error.message
              : '部分实例日志采集失败，请核对 SSH、权限与日志格式';
        }
      }
    } catch (error) {
      failure =
        error instanceof LogSourceUnavailable
          ? error.message
          : signal.aborted
            ? '采集已中断或超时'
            : dockerDiagnostic(error, '服务日志采集失败，请核对服务器 SSH、服务标识与读取权限');
    } finally {
      await db.transaction().execute(async (tx) => {
        const own = await tx
          .updateTable('service_log_sources')
          .set({
            lease: null,
            lease_until: 0,
            ...(!this.shutdown.signal.aborted && {
              error: failure || null,
              next_at: Date.now() + (failure ? 60000 : more ? 1000 : 30000),
              ...(!failure && { succeeded_at: Date.now() }),
            }),
          })
          .where('id', '=', id)
          .where('lease', '=', lease)
          .where('lease_until', '>', Date.now())
          .where('enabled', '=', 1)
          .returning('id')
          .executeTakeFirst();
        if (own)
          await tx
            .deleteFrom('service_log_entries')
            .where(
              'id',
              'in',
              tx
                .selectFrom('service_log_entries')
                .select('id')
                .where('source_id', '=', id)
                .orderBy('at', 'desc')
                .orderBy('id', 'desc')
                .offset(maxEntriesPerSource)
                .limit(3000),
            )
            .execute();
      });
    }
  }
}
