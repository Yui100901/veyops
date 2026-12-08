import {
  Injectable,
  Logger,
  NotFoundException,
  type OnApplicationBootstrap,
  type OnModuleDestroy,
} from '@nestjs/common';
import { createHash, randomUUID } from 'node:crypto';
import type { Selectable, Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { SshService } from '../../infrastructure/ssh/ssh.service';
import { ServersService } from '../servers/servers.service';
import {
  monitorActivity,
  monitorEventQuery,
  monitorEvents,
  monitorLocations,
} from './monitor-activity';
import { parseMonitorSelector } from './monitor-selector';
import {
  emptyObservation,
  observationChanges,
  sampleLocation,
  type MonitorObservation,
} from './runtime-observation';
import type { NotificationLevel } from '../notifications/notification.types';

type Stored = Selectable<Database['service_monitor_observations']>;
const interval = 30_000,
  leaseTime = 60_000,
  concurrency = 4;
function readObservation(state: Stored): MonitorObservation {
  return {
    status: state.status,
    checkedAt: state.checked_at === null ? null : Number(state.checked_at),
    message: state.message,
    instances: JSON.parse(state.instances_json),
  };
}

@Injectable()
export class ServiceMonitorObservations implements OnApplicationBootstrap, OnModuleDestroy {
  private readonly logger = new Logger(ServiceMonitorObservations.name);
  private readonly stop = new AbortController();
  private readonly running = new Map<string, Promise<void>>();
  private timer?: NodeJS.Timeout;
  private polling?: Promise<void>;
  constructor(
    private readonly database: DatabaseService,
    private readonly ssh: SshService,
    private readonly servers: ServersService,
  ) {}
  onApplicationBootstrap() {
    if (process.env.WORKER_ENABLED !== 'false') this.start();
  }
  start() {
    if (this.timer || this.stop.signal.aborted) return;
    this.timer = setInterval(
      () => void this.tick().catch(() => this.logger.warn('服务状态调度失败，下轮将重试')),
      5000,
    );
    this.timer.unref();
  }
  async onModuleDestroy() {
    clearInterval(this.timer);
    this.stop.abort();
    await Promise.allSettled([this.polling, ...this.running.values()]);
  }
  private active() {
    return monitorLocations(this.database.db)
      .where('l.monitor_enabled', '=', 1)
      .where('l.removed_at', 'is', null)
      .where('h.is_active', '=', 1);
  }
  private async requireMonitor(id: string) {
    const row = await this.database.db
      .selectFrom('service_monitors as m')
      .leftJoin('services as s', 's.id', 'm.service_id')
      .leftJoin('projects as p', 'p.id', 'm.project_id')
      .select('m.id')
      .where('m.id', '=', id)
      .where('p.deleted_at', 'is', null)
      .where('s.archived_at', 'is', null)
      .executeTakeFirst();
    if (row) return;
    const projectService = await this.database.db
      .selectFrom('services as s')
      .innerJoin('projects as p', 'p.id', 's.project_id')
      .select('s.id')
      .where('s.id', '=', id)
      .where('s.archived_at', 'is', null)
      .where('p.deleted_at', 'is', null)
      .executeTakeFirst();
    if (!projectService) throw new NotFoundException('服务监控不存在');
  }
  async forLocations(ids: readonly string[]) {
    const results = new Map<string, MonitorObservation>();
    for (let i = 0; i < ids.length; i += 300) {
      const rows = await this.database.db
        .selectFrom('service_monitor_observations')
        .selectAll()
        .where('location_id', 'in', ids.slice(i, i + 300))
        .execute();
      for (const row of rows) results.set(row.location_id, readObservation(row));
    }
    return results;
  }
  activity(limit: number) {
    return monitorActivity(this.database.db, limit);
  }
  async eventContext(eventId: string) {
    const row = await monitorEventQuery(this.database.db)
      .where('e.id', '=', eventId)
      .select([
        'e.id',
        'm.id as monitorId',
        'l.id as locationId',
        'l.server_id as serverId',
        'h.name as serverName',
        'e.message',
      ])
      .executeTakeFirst();
    if (!row) throw new NotFoundException('监控事件不存在或已归档');
    return row;
  }
  async responseContext(executionId: string) {
    return (
      (await monitorEventQuery(this.database.db)
        .innerJoin('service_monitor_responses as r', 'r.event_id', 'e.id')
        .where('r.id', '=', executionId)
        .select(['e.id', 'm.id as monitorId', 'l.id as locationId'])
        .executeTakeFirst()) ?? null
    );
  }
  async events(id: string, limit: number, locationId?: string, cursor?: string, eventId?: string) {
    await this.requireMonitor(id);
    const rows = await monitorEvents(this.database.db, limit + 1, id, locationId, cursor, eventId);
    const items = rows.slice(0, limit);
    const last = items.at(-1);
    const ids = items.map((e) => e.id);
    const responses = ids.length
      ? await this.database.db
          .selectFrom('service_monitor_responses as r')
          .innerJoin('operation_plans as p', 'p.id', 'r.plan_id')
          .leftJoin('execution_flow_runs as f', 'f.id', 'r.run_id')
          .select([
            'r.event_id as eventId',
            'r.plan_id as planId',
            'p.name as planName',
            'r.run_id as runId',
            'f.project_id as projectId',
            'r.task_id as taskId',
          ])
          .where('r.event_id', 'in', ids)
          .orderBy('r.created_at')
          .execute()
      : [];
    return {
      items: items.map((e) => ({ ...e, responses: responses.filter((r) => r.eventId === e.id) })),
      nextCursor: rows.length > limit && last ? last.createdAt + '.' + last.id : null,
    };
  }
  async refresh(id: string, locationId?: string) {
    await this.requireMonitor(id);
    const rows = await this.active()
      .where('m.id', '=', id)
      .$if(!!locationId, (q) => q.where('l.id', '=', locationId!))
      .select('l.id')
      .execute();
    if (locationId && !rows.length) throw new NotFoundException('该监控位置不存在或已停用');
    for (let i = 0; i < rows.length; i += concurrency)
      await Promise.all(rows.slice(i, i + concurrency).map((r) => this.enqueue(r.id, true)));
    return { items: rows.map((r) => r.id) };
  }
  async tick() {
    if (this.polling) return this.polling;
    this.polling = this.poll().finally(() => {
      this.polling = undefined;
    });
    return this.polling;
  }
  private async poll() {
    const now = Date.now();
    const rows = await this.active()
      .leftJoin('service_monitor_observations as o', 'o.location_id', 'l.id')
      .select('l.id')
      .where((eb) =>
        eb.or([
          eb('o.location_id', 'is', null),
          eb.and([eb('o.next_at', '<=', now), eb('o.lease_until', '<=', now)]),
        ]),
      )
      .orderBy((eb) => eb.fn.coalesce('o.next_at', eb.val(0)))
      .orderBy('l.id')
      .limit(concurrency)
      .execute();
    await Promise.all(rows.map((r) => this.enqueue(r.id, false)));
  }
  private enqueue(id: string, force: boolean) {
    const pending = this.running.get(id);
    if (pending) return pending;
    const promise = this.collect(id, force).finally(() => this.running.delete(id));
    this.running.set(id, promise);
    return promise;
  }
  private async collect(id: string, force: boolean) {
    const row = await this.active()
      .where('l.id', '=', id)
      .select([
        'l.id',
        'l.monitor_id',
        'l.server_id',
        'l.type',
        'l.selector_json',
        'm.runtime_name',
        'h.host',
        'h.port',
        'h.host_key_fingerprint',
      ])
      .executeTakeFirst();
    if (!row) return;
    const db = this.database.db,
      now = Date.now(),
      lease = randomUUID();
    const configKey = createHash('sha256').update(JSON.stringify(row)).digest('hex');
    await db
      .insertInto('service_monitor_observations')
      .values({
        location_id: id,
        status: 'PENDING',
        checked_at: null,
        message: '等待首次采样',
        instances_json: '[]',
        config_key: configKey,
        next_at: 0,
        lease: null,
        lease_until: 0,
      })
      .onConflict((c) => c.column('location_id').doNothing())
      .execute();
    const prior = await db
      .updateTable('service_monitor_observations')
      .set({ lease, lease_until: now + leaseTime })
      .where('location_id', '=', id)
      .where('lease_until', '<=', now)
      .$if(!force, (q) => q.where('next_at', '<=', now))
      .returningAll()
      .executeTakeFirst();
    if (!prior) return;
    let sample: MonitorObservation;
    const previous = prior.config_key === configKey ? readObservation(prior) : emptyObservation();
    const signal = AbortSignal.any([this.stop.signal, AbortSignal.timeout(40_000)]);
    try {
      const selector = parseMonitorSelector(
        JSON.parse(row.selector_json),
        row.type,
        row.runtime_name,
      );
      const target = await this.servers.get(row.server_id);
      try {
        sample = await sampleLocation(
          this.ssh,
          target,
          row.type,
          selector,
          row.runtime_name,
          signal,
        );
      } catch {
        sample = {
          status: 'UNREACHABLE',
          message: '无法通过 SSH 读取服务器，请检查连接与认证',
          instances: [],
          checkedAt: Date.now(),
        };
      }
    } catch {
      sample = {
        status: 'UNKNOWN',
        message: '服务器或部署位置配置不可用',
        instances: [],
        checkedAt: Date.now(),
      };
    }
    if (this.stop.signal.aborted) return;
    // Preserve the last observed instance identities across a transport failure.
    // This lets the next successful sample detect restarts during that interval.
    if (sample.status === 'UNREACHABLE' || sample.status === 'UNKNOWN')
      sample.instances = previous.instances;
    await db.transaction().execute(async (tx) => {
      const location = await tx
        .updateTable('service_log_sources')
        .set((eb) => ({ id: eb.ref('id') }))
        .where('id', '=', id)
        .where('monitor_enabled', '=', 1)
        .where('removed_at', 'is', null)
        .where('selector_json', '=', row.selector_json)
        .where('server_id', '=', row.server_id)
        .where('type', '=', row.type)
        .where((eb) =>
          eb.exists(
            monitorLocations(tx)
              .select('l.id')
              .where('l.id', '=', id)
              .where('h.is_active', '=', 1)
              .where('h.host', '=', row.host)
              .where('h.port', '=', row.port)
              .where(
                'h.host_key_fingerprint',
                row.host_key_fingerprint === null ? 'is' : '=',
                row.host_key_fingerprint,
              )
              .where('m.runtime_name', row.runtime_name === null ? 'is' : '=', row.runtime_name),
          ),
        )
        .returning('alerts_enabled')
        .executeTakeFirst();
      if (!location) return;
      const saved = await tx
        .updateTable('service_monitor_observations')
        .set({
          status: sample.status,
          checked_at: sample.checkedAt,
          message: sample.message,
          instances_json: JSON.stringify(sample.instances),
          config_key: configKey,
          lease: null,
          lease_until: 0,
          next_at: Date.now() + interval,
        })
        .where('location_id', '=', id)
        .where('lease', '=', lease)
        .returning('location_id')
        .executeTakeFirst();
      if (!saved) return;
      for (const event of observationChanges(previous, sample)) {
        const eventId = randomUUID();
        const level: NotificationLevel =
          event.kind === 'RECOVERED' || event.kind === 'RUNNING'
            ? 'NORMAL'
            : event.kind === 'RESTARTED' || event.kind === 'UNKNOWN'
              ? 'WARNING'
              : 'FAILURE';
        await tx
          .insertInto('service_monitor_events')
          .values({
            id: eventId,
            location_id: id,
            kind: event.kind,
            status: sample.status,
            level,
            message: event.message,
            instances_json: JSON.stringify(
              (event.instances ?? []).map(({ id, name }) => ({ id, name })),
            ),
            created_at: sample.checkedAt!,
          })
          .execute();
        if (location.alerts_enabled && event.kind !== 'RUNNING') await this.notify(tx, eventId);
      }
    });
  }
  private async notify(tx: Transaction<Database>, eventId: string) {
    const users = await tx
      .selectFrom('users')
      .select('id')
      .where('status', '=', 'ACTIVE')
      .where('role', 'in', ['ADMIN', 'OPERATOR', 'VIEWER'])
      .execute();
    for (let i = 0; i < users.length; i += 100)
      await tx
        .insertInto('service_monitor_notices')
        .values(
          users
            .slice(i, i + 100)
            .map((u) => ({ id: randomUUID(), user_id: u.id, event_id: eventId, read_at: null })),
        )
        .execute();
  }
}
