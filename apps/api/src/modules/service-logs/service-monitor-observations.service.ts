import { dockerAccessFailure, dockerDiagnostic } from '../../infrastructure/docker/diagnostics';
import {
  Injectable,
  Logger,
  NotFoundException,
  type OnApplicationBootstrap,
  type OnModuleDestroy,
} from '@nestjs/common';
import { createHash, randomUUID } from 'node:crypto';
import type { Selectable } from 'kysely';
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
import { deliverMonitorSample } from './monitor-alert-delivery';
import { parseMonitorSelector } from './monitor-selector';
import {
  emptyObservation,
  pendingObservationRow,
  observationChanges,
  sampleLocation,
  type MonitorObservation,
  type MonitorEventKind,
} from './runtime-observation';
import { ServiceSampleQueue, type SampleTarget } from './service-sample-queue';
import type { NotificationLevel } from '../notifications/notification.types';

type Stored = Selectable<Database['service_monitor_observations']>;
const interval = 30_000,
  leaseTime = 60_000;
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
  private readonly queue = new ServiceSampleQueue(
    3,
    (cutoff, busyHosts, limit) => this.due(cutoff, busyHosts, limit),
    (target, manual) => this.collect(target, manual),
  );
  private timer?: NodeJS.Timeout;
  constructor(
    private readonly database: DatabaseService,
    private readonly ssh: SshService,
    private readonly servers: ServersService,
  ) {}
  onApplicationBootstrap() {
    if (process.env.WORKER_ENABLED !== 'false') this.start();
  }
  start() {
    if (
      this.timer ||
      this.stop.signal.aborted ||
      process.env.GO_CONTROL_MODULES?.split(',').some((name) => name.trim() === 'service-sampling')
    )
      return;
    const warn = () => this.logger.warn('服务状态调度失败，下轮将重试');
    this.timer = setInterval(() => this.queue.schedule(warn), 5000);
    this.timer.unref();
  }
  async onModuleDestroy() {
    clearInterval(this.timer);
    this.stop.abort();
    await this.queue.close();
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
      .select(['l.id', 'l.server_id as serverId'])
      .execute();
    if (locationId && !rows.length) throw new NotFoundException('该监控位置不存在或已停用');
    await this.queue.refresh(rows);
    return { items: rows.map((r) => r.id) };
  }
  tick() {
    return this.queue.tick();
  }
  private due(now: number, busyHosts: readonly string[], limit: number) {
    return this.active()
      .leftJoin('service_monitor_observations as o', 'o.location_id', 'l.id')
      .select(['l.id', 'l.server_id as serverId'])
      .$if(busyHosts.length > 0, (q) => q.where('l.server_id', 'not in', busyHosts))
      .where((eb) =>
        eb.or([
          eb('o.location_id', 'is', null),
          eb.and([eb('o.next_at', '<=', now), eb('o.lease_until', '<=', now)]),
        ]),
      )
      .orderBy((eb) => eb.fn.coalesce('o.next_at', eb.val(0)))
      .orderBy('l.id')
      .limit(limit)
      .execute();
  }
  private async collect({ id, serverId }: SampleTarget, force: boolean) {
    const row = await this.active()
      .where('l.id', '=', id)
      .where('l.server_id', '=', serverId)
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
        'h.docker_socket_path',
      ])
      .executeTakeFirst();
    if (!row) return;
    const db = this.database.db,
      now = Date.now(),
      lease = randomUUID();
    const configKey = createHash('sha256').update(JSON.stringify(row)).digest('hex');
    await db
      .insertInto('service_monitor_observations')
      .values(pendingObservationRow(id, now))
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
      } catch (error) {
        const fallback = '无法通过 SSH 读取服务器，请检查连接与认证';
        const message = dockerDiagnostic(error, fallback);
        sample = {
          status:
            message !== fallback && dockerAccessFailure(error)?.code !== 'SSH_UNAVAILABLE'
              ? 'UNKNOWN'
              : 'UNREACHABLE',
          message,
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
    if (this.stop.signal.aborted) {
      await db
        .updateTable('service_monitor_observations')
        .set({ lease: null, lease_until: 0 })
        .where('location_id', '=', id)
        .where('lease', '=', lease)
        .execute();
      return;
    }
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
              .where('h.docker_socket_path', '=', row.docker_socket_path)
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
          next_at:
            Date.now() +
            (sample.status === 'UNREACHABLE' || sample.status === 'UNKNOWN'
              ? 2 * interval
              : interval),
        })
        .where('location_id', '=', id)
        .where('lease', '=', lease)
        .returning('location_id')
        .executeTakeFirst();
      if (!saved) return;
      const changes: { id: string; kind: MonitorEventKind }[] = [];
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
        changes.push({ id: eventId, kind: event.kind });
      }
      await deliverMonitorSample(
        tx,
        {
          locationId: id,
          serverId: row.server_id,
          previous: previous.status,
          status: sample.status,
          checkedAt: sample.checkedAt!,
          enabled: Boolean(location.alerts_enabled),
        },
        changes,
      );
    });
  }
}
