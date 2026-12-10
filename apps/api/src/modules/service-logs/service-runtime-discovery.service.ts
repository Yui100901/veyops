import {
  Injectable,
  NotFoundException,
  Logger,
  type OnApplicationBootstrap,
  type OnModuleDestroy,
} from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import type { Transaction } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import type { Database } from '../../core/database/schema';
import { lockProjectGraph } from '../projects/project-guards';
import { ServersService } from '../servers/servers.service';
import { matchesRuntimeSelector, type HostRuntime } from './host-runtime-inventory';
import { parseMonitorSelector, type MonitorSelector } from './monitor-selector';
import { RuntimeServices } from './runtime-services.service';
import {
  collectionSettings,
  insertMonitorLocation,
  type MonitorLocationInput,
  type ServiceLogType,
} from './service-log-config';

type Job = Database['service_runtime_discovery'];
const engines: ServiceLogType[] = ['DOCKER', 'SYSTEMD'];
const retryDelay = [15_000, 60_000, 300_000, 900_000, 3600_000];

function discoveredSelectors(
  items: HostRuntime[],
  runtimeName: string,
  composeProjects: Set<string>,
) {
  const matches = new Map<string, { type: ServiceLogType; selector: MonitorSelector }>();
  for (const item of items) {
    if (item.type === 'DOCKER' && item.runtimeLabel && item.runtimeLabel !== runtimeName) continue;
    let selector: MonitorSelector = { kind: 'RUNTIME_NAME' };
    if (
      item.type === 'DOCKER' &&
      item.composeService &&
      item.composeProject &&
      composeProjects.has(item.composeProject)
    ) {
      selector = {
        kind: 'COMPOSE_SERVICE',
        project: item.composeProject,
        service: item.composeService,
      };
      try {
        parseMonitorSelector(selector, item.type, runtimeName);
      } catch {
        continue;
      }
    } else if (!matchesRuntimeSelector(item, selector, runtimeName)) continue;
    matches.set(JSON.stringify([item.type, selector]), { type: item.type, selector });
  }
  return [...matches.values()];
}

@Injectable()
export class ServiceRuntimeDiscovery implements OnApplicationBootstrap, OnModuleDestroy {
  private readonly logger = new Logger(ServiceRuntimeDiscovery.name);
  private readonly stop = new AbortController();
  private timer?: NodeJS.Timeout;
  private polling?: Promise<void>;
  constructor(
    private readonly store: DatabaseService,
    private readonly servers: ServersService,
    private readonly runtimes: RuntimeServices,
  ) {}
  onApplicationBootstrap() {
    if (
      process.env.WORKER_ENABLED !== 'false' &&
      !process.env.GO_CONTROL_MODULES?.split(',').some((m) => m.trim() === 'runtime-discovery')
    )
      this.start();
  }
  listIssues(serviceId: string) {
    return this.store.db
      .selectFrom('service_runtime_discovery as d')
      .innerJoin('services as s', 's.id', 'd.service_id')
      .innerJoin('projects as p', 'p.id', 's.project_id')
      .innerJoin('servers as h', 'h.id', 'd.server_id')
      .where('p.deleted_at', 'is', null)
      .where('s.archived_at', 'is', null)
      .where('d.service_id', '=', serviceId)
      .where('d.suppressed', '=', 0)
      .where('d.last_error', 'is not', null)
      .select([
        'd.server_id as serverId',
        'h.name as serverName',
        'd.last_error as message',
        'd.next_at as nextAt',
      ])
      .orderBy('h.name')
      .execute();
  }
  async retry(serviceId: string, serverId: string) {
    if (!(await this.listIssues(serviceId)).some((i) => i.serverId === serverId))
      throw new NotFoundException('未找到待重试的接入记录');
    const result = await this.store.db
      .updateTable('service_runtime_discovery')
      .where('service_id', '=', serviceId)
      .where('server_id', '=', serverId)
      .where('suppressed', '=', 0)
      .where('last_error', 'is not', null)
      .set((eb) => ({
        revision: eb('revision', '+', 1),
        next_at: Date.now(),
        attempts: 0,
        last_error: null,
      }))
      .executeTakeFirst();
    return { queued: Number(result.numUpdatedRows) > 0 };
  }
  start() {
    if (this.timer || this.stop.signal.aborted) return;
    this.timer = setInterval(
      () => void this.tick().catch(() => this.logger.warn('服务发现调度失败，将重试')),
      5000,
    );
    this.timer.unref();
  }
  async onModuleDestroy() {
    clearInterval(this.timer);
    this.stop.abort();
    await Promise.allSettled([this.polling]);
  }
  tick() {
    return (this.polling ??= this.poll().finally(() => {
      this.polling = undefined;
    }));
  }
  private async poll() {
    const jobs = await this.store.db
      .selectFrom('service_runtime_discovery as d')
      .innerJoin('services as s', 's.id', 'd.service_id')
      .innerJoin('projects as p', 'p.id', 's.project_id')
      .innerJoin('servers as h', 'h.id', 'd.server_id')
      .where('s.archived_at', 'is', null)
      .where('p.deleted_at', 'is', null)
      .where('h.is_active', '=', 1)
      .where('d.suppressed', '=', 0)
      .where('d.next_at', '<=', Date.now())
      .selectAll('d')
      .orderBy('d.next_at')
      .orderBy('d.service_id')
      .orderBy('d.server_id')
      .limit(4)
      .execute();
    const results = await Promise.allSettled(jobs.map((job) => this.process(job)));
    if (results.some((result) => result.status === 'rejected'))
      this.logger.warn('部分服务发现任务失败，将在租约到期后重试');
  }
  private async process(job: Job) {
    const db = this.store.db;
    const key = (tx = db) =>
      tx
        .updateTable('service_runtime_discovery')
        .where('service_id', '=', job.service_id)
        .where('server_id', '=', job.server_id)
        .where('suppressed', '=', 0);
    // Advancing revision invalidates older probes and concurrent workers. An expired claim is retryable.
    const claimed = await key()
      .where('revision', '=', job.revision)
      .where('next_at', '<=', Date.now())
      .set({ revision: job.revision + 1, next_at: Date.now() + 60_000 })
      .returning('revision')
      .executeTakeFirst();
    if (!claimed) return;
    const attempt = job.attempts + 1;
    const delay = retryDelay[job.attempts];
    const next = delay === undefined ? null : Date.now() + delay;
    const host = await this.servers.get(job.server_id).catch(() => undefined);
    if (!host) {
      await key()
        .where('revision', '=', claimed.revision)
        .set({ attempts: attempt, next_at: next, last_error: '服务器不可用，无法读取服务清单' })
        .execute();
      return;
    }
    const signal = AbortSignal.any([this.stop.signal, AbortSignal.timeout(40_000)]);
    const inventory = await Promise.allSettled(
      engines.map((type) => this.runtimes.inventory(host, type, signal)),
    );
    if (this.stop.signal.aborted) return;
    const items = inventory.flatMap((result) =>
      result.status === 'fulfilled' ? result.value : [],
    );
    await db.transaction().execute(async (tx) => {
      await lockProjectGraph(tx);
      const current = await key(tx)
        .where('revision', '=', claimed.revision)
        .set({
          attempts: attempt,
          next_at: next,
          last_error: inventory.some((r) => r.status === 'rejected')
            ? '未能读取全部运行清单，请核对服务器连接和运行时权限'
            : '未在实际部署服务器找到匹配的容器或 systemd 单元',
        })
        .returning('service_id')
        .executeTakeFirst();
      if (!current) return;
      const target = await tx
        .selectFrom('servers')
        .select('id')
        .where('id', '=', host.id)
        .where('is_active', '=', 1)
        .where('host', '=', host.host)
        .where('port', '=', host.port)
        .where('username', '=', host.username)
        .where('docker_socket_path', '=', host.dockerSocketPath)
        .where(
          'host_key_fingerprint',
          host.hostKeyFingerprint ? '=' : 'is',
          host.hostKeyFingerprint || null,
        )
        .executeTakeFirst();
      if (!target || !items.length) return;
      const service = await tx
        .selectFrom('services as s')
        .innerJoin('projects as p', 'p.id', 's.project_id')
        .where('s.id', '=', job.service_id)
        .where('s.archived_at', 'is', null)
        .where('p.deleted_at', 'is', null)
        .select(['s.id', 's.name', 's.project_id', 's.runtime_name'])
        .executeTakeFirst();
      if (!service?.runtime_name) return;
      const releases = await tx
        .selectFrom('deployment_records as d')
        .innerJoin('pipeline_runs as r', 'r.id', 'd.pipeline_run_id')
        .where('d.service_id', '=', service.id)
        .where('d.server_id', '=', job.server_id)
        .where('d.status', '=', 'SUCCESS')
        .where((eb) =>
          eb.or([
            eb('d.compose_release_json', 'is not', null),
            eb('r.artifact_type_snapshot', '=', 'DOCKER_IMAGE'),
          ]),
        )
        .select(['d.environment_id', 'd.compose_release_json'])
        .distinct()
        .execute();
      const projects = new Set<string>(
        releases.map((r) => {
          const compose = JSON.parse(r.compose_release_json ?? '{}') as { composeProject?: string };
          return (
            compose.composeProject ??
            `veyops-${service.id.slice(0, 8)}-${r.environment_id.slice(0, 8)}`
          );
        }),
      );
      const candidates = discoveredSelectors(items, service.runtime_name, projects);
      if (!candidates.length) {
        const configured = await tx
          .selectFrom('service_log_sources')
          .select(['type', 'selector_json'])
          .where('monitor_id', '=', service.id)
          .where('server_id', '=', job.server_id)
          .where('removed_at', 'is', null)
          .execute();
        if (
          !configured.some((l) =>
            items.some(
              (i) =>
                i.type === l.type &&
                matchesRuntimeSelector(
                  i,
                  parseMonitorSelector(JSON.parse(l.selector_json), l.type, service.runtime_name),
                  service.runtime_name,
                ),
            ),
          )
        )
          return;
      }
      await this.bind(tx, service, job.server_id, items, candidates);
      await key(tx)
        .where('revision', '=', claimed.revision)
        .set({
          next_at: inventory.every((r) => r.status === 'fulfilled') ? null : next,
          last_error: null,
        })
        .execute();
    });
  }
  private async bind(
    tx: Transaction<Database>,
    service: { id: string; name: string; project_id: string; runtime_name: string | null },
    serverId: string,
    items: HostRuntime[],
    candidates: ReturnType<typeof discoveredSelectors>,
  ) {
    // Retained source rows include locations explicitly disabled or removed by either editor.
    const previous = await tx
      .selectFrom('service_log_sources')
      .where('monitor_id', '=', service.id)
      .selectAll()
      .execute();
    const existing = previous
      .filter((l) => l.server_id === serverId)
      .map((l) => ({
        type: l.type,
        selector: parseMonitorSelector(JSON.parse(l.selector_json), l.type, service.runtime_name),
      }));
    const added: (MonitorLocationInput & { id: string })[] = [];
    for (const candidate of candidates) {
      const matches = items.filter(
        (i) =>
          i.type === candidate.type &&
          matchesRuntimeSelector(i, candidate.selector, service.runtime_name),
      );
      const overlaps = [...existing, ...added].some(
        (l) =>
          l.type === candidate.type &&
          matches.some((i) => matchesRuntimeSelector(i, l.selector, service.runtime_name)),
      );
      if (!overlaps)
        added.push({
          id: randomUUID(),
          serverId,
          ...candidate,
          logsEnabled: false,
          monitorEnabled: true,
          alertsEnabled: true,
        });
    }
    if (!added.length) return;
    const monitor = await tx
      .insertInto('service_monitors')
      .values({
        id: service.id,
        name: service.name,
        project_id: service.project_id,
        service_id: service.id,
        runtime_name: service.runtime_name,
        revision: 1,
      })
      .onConflict((c) =>
        c.column('id').doUpdateSet((eb) => ({ revision: eb('service_monitors.revision', '+', 1) })),
      )
      .returningAll()
      .executeTakeFirstOrThrow();
    const now = Date.now();
    for (const location of added)
      await insertMonitorLocation(
        tx,
        monitor,
        location.id,
        location,
        JSON.stringify(location.selector),
        now,
      );
    const retained: MonitorLocationInput[] = previous
      .filter((l) => l.removed_at === null)
      .map((l) => ({
        id: l.id,
        serverId: l.server_id,
        type: l.type,
        selector: JSON.parse(l.selector_json),
        logsEnabled: Boolean(l.enabled),
        monitorEnabled: Boolean(l.monitor_enabled),
        alertsEnabled: Boolean(l.alerts_enabled),
      }));
    await tx
      .updateTable('services')
      .where('id', '=', service.id)
      .set((eb) => ({
        revision: eb('revision', '+', 1),
        updated_at: now,
        log_settings_json: JSON.stringify(collectionSettings([...retained, ...added])),
      }))
      .execute();
  }
}
