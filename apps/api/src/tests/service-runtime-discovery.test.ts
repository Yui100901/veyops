import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { DatabaseService } from '../core/database/database.service';
import { serviceDiscoveryMigration } from '../core/database/service-discovery-migration';
import { monitorEventContextMigration } from '../core/database/monitor-event-context-migration';
import { AuditService } from '../modules/audit/audit.service';
import { DeploymentsService } from '../modules/deployments/deployments.service';
import type { ServersService } from '../modules/servers/servers.service';
import type { HostRuntime } from '../modules/service-logs/host-runtime-inventory';
import {
  queueShellDiscovery,
  queueServiceDiscovery,
} from '../modules/service-logs/project-service-deployment';
import type { RuntimeServices } from '../modules/service-logs/runtime-services.service';
import type { ServiceMonitorObservations } from '../modules/service-logs/service-monitor-observations.service';
import { ServiceMonitorsService } from '../modules/service-logs/service-monitors.service';
import { ServiceRuntimeDiscovery } from '../modules/service-logs/service-runtime-discovery.service';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

async function checkDiscovery(url?: string) {
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const store = new DatabaseService();
  await store.onModuleInit();
  const db = store.db;
  const projectId = randomUUID(),
    serviceId = randomUUID(),
    serverId = randomUUID(),
    userId = randomUUID();
  const environmentId = randomUUID(),
    pipelineId = randomUUID(),
    versionId = randomUUID(),
    taskId = randomUUID(),
    taskTargetId = randomUUID(),
    runId = randomUUID(),
    recordId = randomUUID();
  const time = { created_at: 1, updated_at: 1 };
  const runtimeName = 'shop.api';
  let hostAvailable = false,
    unitAvailable = false;
  let items: HostRuntime[] = [
    {
      id: 'a'.repeat(64),
      name: runtimeName,
      runtimeLabel: 'some.other',
      type: 'DOCKER',
      image: 'shop',
      detail: 'Up',
      status: 'RUNNING',
      active: true,
    },
    {
      id: 'b'.repeat(64),
      name: 'other-api-1',
      composeProject: 'unrelated',
      composeService: 'api',
      type: 'DOCKER',
      image: 'shop',
      detail: 'Up',
      status: 'RUNNING',
      active: true,
    },
  ];
  const servers = {
    get: async () => {
      if (!hostAvailable) throw new Error('offline');
      return {
        id: serverId,
        host: 'test-a',
        port: 22,
        username: 'ops',
        dockerSocketPath: '/var/run/docker.sock',
        hostKeyFingerprint: '',
      };
    },
  } as unknown as ServersService;
  const runtimes = {
    inventory: async (_: unknown, type: HostRuntime['type']) => {
      if (!unitAvailable && type === 'SYSTEMD') throw new Error('systemd unavailable');
      return items.filter((i) => i.type === type);
    },
  } as unknown as RuntimeServices;
  const worker = new ServiceRuntimeDiscovery(store, servers, runtimes);
  const otherWorker = new ServiceRuntimeDiscovery(store, servers, runtimes);
  const monitors = new ServiceMonitorsService(store, new AuditService(store), {
    forLocations: async () => new Map(),
  } as unknown as ServiceMonitorObservations);
  const enqueue = () => queueServiceDiscovery(db, projectId, { serviceId, serverId });
  const job = () =>
    db
      .selectFrom('service_runtime_discovery')
      .selectAll()
      .where('service_id', '=', serviceId)
      .executeTakeFirstOrThrow();
  const due = () =>
    db
      .updateTable('service_runtime_discovery')
      .set({ next_at: 0 })
      .where('service_id', '=', serviceId)
      .execute();
  try {
    await db
      .insertInto('users')
      .values({
        id: userId,
        username: 'discovery',
        role: 'ADMIN',
        password_hash: 'unused',
        ...time,
      })
      .execute();
    await db
      .insertInto('projects')
      .values({ id: projectId, name: 'Shop', slug: 'shop', created_by: userId, ...time })
      .execute();
    await db
      .insertInto('services')
      .values({
        id: serviceId,
        project_id: projectId,
        name: 'API',
        slug: 'api',
        runtime_name: runtimeName,
        ...time,
      })
      .execute();
    await db
      .insertInto('servers')
      .values({ id: serverId, name: 'test-a', host: 'test-a', username: 'ops', ...time })
      .execute();
    await db
      .insertInto('environments')
      .values({ id: environmentId, name: 'test', slug: 'test', project_id: projectId, ...time })
      .execute();
    await db
      .insertInto('pipelines')
      .values({
        id: pipelineId,
        project_id: projectId,
        service_id: serviceId,
        name: 'delivery',
        ...time,
      })
      .execute();
    await db
      .insertInto('pipeline_versions')
      .values({
        id: versionId,
        pipeline_id: pipelineId,
        version: 1,
        definition_json: '{}',
        created_by: userId,
        created_at: 1,
      })
      .execute();
    await db
      .insertInto('tasks')
      .values({
        id: taskId,
        task_type: 'PIPELINE',
        created_by: userId,
        project_id: projectId,
        service_id: serviceId,
        environment_id: environmentId,
        status: 'SUCCESS',
        payload_json: '{}',
        ...time,
      })
      .execute();
    await db
      .insertInto('task_targets')
      .values({
        id: taskTargetId,
        task_id: taskId,
        server_id: serverId,
        status: 'SUCCESS',
        server_name_snapshot: 'test-a',
        host_snapshot: 'test-a',
      })
      .execute();
    await db
      .insertInto('pipeline_runs')
      .values({
        id: runId,
        task_id: taskId,
        pipeline_id: pipelineId,
        pipeline_version_id: versionId,
        project_id: projectId,
        service_id: serviceId,
        environment_id: environmentId,
        git_ref: 'main',
        commit_sha: 'a'.repeat(40),
        build_location_snapshot: 'TARGET',
        artifact_type_snapshot: 'DOCKER_IMAGE',
        created_at: 1,
      })
      .execute();
    await db
      .insertInto('deployment_records')
      .values({
        id: recordId,
        pipeline_run_id: runId,
        task_target_id: taskTargetId,
        service_id: serviceId,
        environment_id: environmentId,
        server_id: serverId,
        status: 'RUNNING',
        compose_release_json: JSON.stringify({ composeProject: 'delivery-shop' }),
      })
      .execute();
    const shellId = randomUUID();
    await db
      .insertInto('tasks')
      .values({
        id: shellId,
        task_type: 'GRAPH_MODULE',
        created_by: userId,
        project_id: projectId,
        service_id: serviceId,
        status: 'SUCCESS',
        payload_json: '{}',
        ...time,
      })
      .execute();
    await queueShellDiscovery(db, projectId, shellId);
    assert.deepEqual(await db.selectFrom('service_runtime_discovery').selectAll().execute(), []);
    await db
      .insertInto('task_targets')
      .values({
        id: randomUUID(),
        task_id: shellId,
        server_id: serverId,
        status: 'SUCCESS',
        server_name_snapshot: 'test-a',
        host_snapshot: 'test-a',
      })
      .execute();
    await queueShellDiscovery(db, projectId, shellId);
    assert.equal((await job()).revision, 1);
    assert.equal(await new DeploymentsService(store).finish(recordId, 'SUCCESS'), true);
    assert.equal((await job()).revision, 2);
    // Upgrading a database with historical deployments schedules discovery on their real hosts.
    await monitorEventContextMigration.down!(db);
    await serviceDiscoveryMigration.down!(db);
    await serviceDiscoveryMigration.up(db);
    await monitorEventContextMigration.up(db);
    assert.equal((await job()).next_at, 0);
    await worker.tick();
    assert.equal((await job()).attempts, 1);
    assert.match((await worker.listIssues(serviceId))[0]!.message!, /服务器/);
    hostAvailable = true;
    assert.equal((await worker.retry(serviceId, serverId)).queued, true);
    await worker.tick();
    assert.equal((await monitors.get(serviceId)).revision, 0);
    items = [...items, { ...items[1]!, id: 'c'.repeat(64), composeProject: 'delivery-shop' }];
    await due();
    await Promise.all([worker.tick(), otherWorker.tick()]);
    const initial = await monitors.get(serviceId);
    assert.equal(initial.revision, 1);
    assert.equal(initial.locations.length, 1);
    const loc = initial.locations[0]!;
    assert.deepEqual(loc.selector, {
      kind: 'COMPOSE_SERVICE',
      project: 'delivery-shop',
      service: 'api',
    });
    assert.equal(loc.monitorEnabled, true);
    assert.equal(loc.alertsEnabled, true);
    assert.equal(loc.logsEnabled, false);
    assert.ok((await job()).next_at);
    unitAvailable = true;
    items.push({
      id: runtimeName + '.service',
      name: runtimeName + '.service',
      type: 'SYSTEMD',
      status: 'RUNNING',
      active: true,
      image: null,
      detail: 'active',
    });
    await due();
    await worker.tick();
    const both = await monitors.get(serviceId);
    assert.equal(both.locations.length, 2);
    assert.equal((await job()).next_at, null);
    // Keep Docker logs but disable monitoring. Remove the systemd location entirely.
    await monitors.save(
      {
        expectedRevision: both.revision,
        locations: [{ ...loc, logsEnabled: true, monitorEnabled: false, alertsEnabled: false }],
      },
      userId,
      serviceId,
    );
    await enqueue();
    await worker.tick();
    const saved = await monitors.get(serviceId);
    assert.equal(saved.locations.length, 1);
    assert.equal(saved.locations[0]?.monitorEnabled, false);
    assert.equal(saved.locations[0]?.logsEnabled, true);
    await monitors.remove(serviceId, userId);
    await enqueue();
    await worker.tick();
    assert.equal((await job()).suppressed, 1);
    assert.equal((await monitors.get(serviceId)).revision, 0);
    await monitorEventContextMigration.down!(db);
    await serviceDiscoveryMigration.down!(db);
    await serviceDiscoveryMigration.up(db);
    await monitorEventContextMigration.up(db);
    assert.equal((await job()).suppressed, 1);
    await monitors.save({ expectedRevision: 0, locations: [loc] }, userId, serviceId);
    assert.equal((await job()).suppressed, 0);
    await enqueue();
    await worker.tick();
    assert.equal((await monitors.get(serviceId)).locations.length, 2);
  } finally {
    await worker.onModuleDestroy();
    await otherWorker.onModuleDestroy();
    await store.onApplicationShutdown();
  }
}
test('successful releases discover real runtime matches, retry partial inventory and preserve manual choices', () =>
  checkDiscovery());
test('PostgreSQL project service discovery', { skip: !postgresTestUrl }, () =>
  withIsolatedPostgres(postgresTestUrl!, checkDiscovery),
);
