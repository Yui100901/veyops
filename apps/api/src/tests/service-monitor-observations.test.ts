import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { test } from 'node:test';
import type { SshService } from '../infrastructure/ssh/ssh.service';
import type { ServersService } from '../modules/servers/servers.service';
import type { NotificationMailService } from '../modules/notifications/notification-mail.service';
import { dockerInstanceSelection, systemdUnit } from '../modules/service-logs/monitor-selector';
import {
  dockerObservation,
  emptyObservation,
  observationChanges,
  sampleLocation,
  systemdObservation,
} from '../modules/service-logs/runtime-observation';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

test('deployment selectors precisely distinguish container names, runtime labels, compose pairs and existing units', () => {
  const a = 'a'.repeat(64),
    b = 'b'.repeat(64),
    c = 'c'.repeat(64);
  const row = (id: string, name: string, ...labels: string[]) =>
    [id, name, ...labels.map((label) => JSON.stringify(label))].join('\t');
  const compose = dockerInstanceSelection(
    { kind: 'COMPOSE_SERVICE', project: 'orders', service: 'api' },
    null,
  );
  assert.match(compose.script, /com.docker.compose.project=orders/);
  assert.match(compose.script, /com.docker.compose.service=api/);
  assert.ok(compose.script.includes('{{json (.Label "com.docker.compose.project")}}'));
  assert.deepEqual(
    compose.parse(
      [
        row(a, 'orders-api-1', 'orders', 'api'),
        row(b, 'sandbox-api-1', 'sandbox', 'api'),
        row(c, 'orders-worker-1', 'orders', 'worker\nmaintenance\twindow'),
      ].join('\n'),
    ),
    [{ id: a, name: 'orders-api-1' }],
  );
  assert.deepEqual(
    dockerInstanceSelection({ kind: 'CONTAINER_NAME', name: 'orders.api' }, null).parse(
      [row(a, 'orders.api', 'other'), row(b, 'orders_api', '')].join('\n'),
    ),
    [{ id: a, name: 'orders.api' }],
  );
  assert.deepEqual(
    dockerInstanceSelection({ kind: 'RUNTIME_NAME' }, 'project.api').parse(
      [row(a, 'alias', 'project.api'), row(b, 'project.api', 'wrong\r\nlabel')].join('\n'),
    ),
    [{ id: a, name: 'alias' }],
  );
  assert.throws(() => compose.parse(row(a, 'orders-api-1', 'orders', 'api', 'extra')));
  assert.throws(() => compose.parse([a, 'orders-api-1', 'null', '"api"'].join('\t')));
  assert.equal(
    systemdUnit({ kind: 'SYSTEMD_UNIT', unit: 'orders@west.service' }, null),
    'orders@west.service',
  );
  assert.throws(() => systemdUnit({ kind: 'SYSTEMD_UNIT', unit: '../orders.service' }, null));
});

test('sampling a running Docker container without a HEALTHCHECK preserves its state', async () => {
  const id = 'a'.repeat(64);
  const target = {
    id: 'test-a',
    name: 'Test A',
    host: 'test-a',
    port: 22,
    username: 'ops',
    credentialId: null,
    hostKeyFingerprint: null,
  };
  const ssh = {
    execute: async (_: unknown, command: string) => {
      if (command.includes('docker ps'))
        return { exitCode: 0, stdout: [id, 'orders-1', '"shop"', '"orders"'].join('\t') };
      assert.match(command, /docker container inspect/);
      // Docker inspect uses missingkey=error; looking up an absent Health with index is safe.
      assert.ok(command.includes('{{with index .State "Health"}}{{.Status}}{{end}}'));
      return { exitCode: 0, stdout: [id, 'running', '', 0, '2026-12-07T00:00:00Z', 0].join('\t') };
    },
  } as unknown as SshService;
  const sample = await sampleLocation(
    ssh,
    target,
    'DOCKER',
    { kind: 'COMPOSE_SERVICE', project: 'shop', service: 'orders' },
    null,
    new AbortController().signal,
  );
  assert.equal(sample.status, 'RUNNING');
  assert.equal(sample.instances[0]?.name, 'orders-1');
});

test('Docker exits, unhealthy containers, automatic restart counters and manual restarts produce stable transitions', () => {
  const id = 'f'.repeat(64),
    list = [{ id, name: 'web' }];
  const measure = (state: string, health: string, restarts: number, start: string, code: number) =>
    dockerObservation(list, [id, state, health, restarts, start, code].join('\t'));
  const running = measure('running', 'healthy', 2, '2026-10-10T00:00:00Z', 0);
  assert.equal(observationChanges(emptyObservation(), running)[0]?.kind, 'RUNNING');
  assert.deepEqual(observationChanges(running, running), []);
  assert.equal(
    observationChanges(running, measure('running', 'healthy', 3, '2026-10-11T00:00:00Z', 0))[0]
      ?.kind,
    'RESTARTED',
  );
  assert.equal(
    observationChanges(running, measure('running', 'healthy', 2, '2026-10-11T00:00:00Z', 0))[0]
      ?.kind,
    'RESTARTED',
  );
  assert.equal(observationChanges(running, measure('exited', '', 2, '', 0))[0]?.kind, 'STOPPED');
  const before = measure('running', 'healthy', 0, 'first-start', 0);
  const after = measure('running', 'healthy', 0, 'second-start', 0);
  assert.deepEqual(observationChanges(before, after), [
    { kind: 'RESTARTED', message: 'web 发生重启', instances: after.instances },
  ]);
  const resumed = observationChanges({ ...before, status: 'UNREACHABLE' }, after);
  assert.deepEqual(
    resumed.map((e) => e.kind),
    ['RECOVERED'],
  );
  assert.match(resumed[0]!.message, /发生重启/);
  assert.equal(measure('running', 'unhealthy', 2, 'now', 0).status, 'FAILED');
  assert.match(observationChanges(running, measure('exited', '', 2, '', 137))[0]!.message, /137/);
  assert.equal(
    systemdObservation('orders.service', 'LoadState=not-found\nActiveState=inactive', 4).status,
    'MISSING',
  );
  assert.equal(systemdObservation('orders.service', 'Access denied', 1).status, 'UNKNOWN');
});

async function checkState(url?: string) {
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { ServiceMonitorObservations } =
    await import('../modules/service-logs/service-monitor-observations.service.js');
  const { NotificationsService } =
    await import('../modules/notifications/notifications.service.js');
  const store = new DatabaseService();
  await store.onModuleInit();
  const a = randomUUID(),
    b = randomUUID(),
    monitor = randomUUID(),
    location = randomUUID(),
    host = randomUUID();
  let output =
    'LoadState=loaded\nActiveState=active\nSubState=running\nNRestarts=0\nInvocationID=first';
  let offline = false;
  const probes: string[] = [];
  const ssh = {
    execute: async (target: { id: string }, command: string) => {
      probes.push(target.id);
      assert.match(command, /systemctl show/);
      assert.match(command, /orders\.service/);
      if (offline) throw new Error('socket unavailable');
      return { exitCode: 0, stdout: output };
    },
  } as unknown as SshService;
  const servers = { get: async (id: string) => ({ id }) } as unknown as ServersService;
  const state = new ServiceMonitorObservations(store, ssh, servers);
  const notifications = new NotificationsService(store, {} as NotificationMailService);
  const db = store.db;
  try {
    for (const id of [a, b])
      await db
        .insertInto('users')
        .values({
          id,
          username: id,
          password_hash: 'unused',
          status: 'ACTIVE',
          role: 'VIEWER',
          created_at: 1,
          updated_at: 1,
        })
        .execute();
    await db
      .insertInto('servers')
      .values({
        id: host,
        name: 'Host B',
        host: 'host-b',
        username: 'ops',
        created_at: 1,
        updated_at: 1,
      })
      .execute();
    await db
      .insertInto('service_monitors')
      .values({
        id: monitor,
        name: 'Orders',
        project_id: null,
        service_id: null,
        revision: 1,
        runtime_name: null,
      })
      .execute();
    await db
      .insertInto('service_log_sources')
      .values({
        id: location,
        monitor_id: monitor,
        project_id: null,
        service_id: null,
        server_id: host,
        type: 'SYSTEMD',
        enabled: 0,
        monitor_enabled: 1,
        alerts_enabled: 1,
        selector_json: JSON.stringify({ kind: 'SYSTEMD_UNIT', unit: 'orders.service' }),
        removed_at: null,
        read_from: 1,
        next_at: 0,
        lease: null,
        lease_until: 0,
        attempted_at: null,
        succeeded_at: null,
        error: null,
      })
      .execute();
    await state.tick();
    assert.equal((await state.forLocations([location])).get(location)?.status, 'RUNNING');
    assert.equal((await notifications.unreadCount(a)).unreadCount, 0);
    output = 'LoadState=loaded\nActiveState=failed\nSubState=failed\nExecMainStatus=1\nNRestarts=0';
    await Promise.all([
      state.refresh(monitor),
      new ServiceMonitorObservations(store, ssh, servers).refresh(monitor),
    ]);
    await state.refresh(monitor);
    const active = await state.activity(1);
    assert.equal(active.issueCount, 1);
    assert.equal(active.monitoredLocations, 1);
    assert.equal(active.issues[0]?.monitorName, 'Orders');
    assert.equal(active.issues[0]?.serverName, 'Host B');
    assert.equal(active.items[0]?.kind, 'FAILED');
    const inbox = await notifications.list(a, { unread: 'true', level: 'FAILURE' });
    assert.equal(inbox.items.length, 1);
    assert.equal(inbox.items[0]?.stage, 'SERVICE_MONITOR');
    assert.equal(inbox.items[0]?.projectId, null);
    await assert.rejects(() => notifications.markRead(b, inbox.items[0]!.id));
    await notifications.markRead(a, inbox.items[0]!.id);
    assert.equal((await notifications.unreadCount(a)).unreadCount, 0);
    assert.equal((await notifications.unreadCount(b)).unreadCount, 1);
    offline = true;
    await state.refresh(monitor);
    await state.refresh(monitor);
    assert.equal((await state.forLocations([location])).get(location)?.status, 'UNREACHABLE');
    offline = false;
    output =
      'LoadState=loaded\nActiveState=active\nSubState=running\nNRestarts=0\nInvocationID=second';
    await state.refresh(monitor);
    assert.equal((await state.activity(10)).issueCount, 0);
    const events = await state.events(monitor, 20);
    assert.deepEqual(events.items.map((e) => e.kind).sort(), [
      'FAILED',
      'RECOVERED',
      'RUNNING',
      'UNREACHABLE',
    ]);
    await notifications.markRead(b);
    assert.equal((await notifications.unreadCount(b)).unreadCount, 0);
    assert.equal((await db.selectFrom('notification_mail').selectAll().execute()).length, 0);
    await db
      .updateTable('service_log_sources')
      .set({ alerts_enabled: 0 })
      .where('id', '=', location)
      .execute();
    output = 'LoadState=not-found\nActiveState=inactive';
    await state.refresh(monitor);
    assert.equal((await state.activity(1)).issues[0]?.status, 'MISSING');
    const originalLocation = await db
      .selectFrom('service_log_sources')
      .where('id', '=', location)
      .selectAll()
      .executeTakeFirstOrThrow();
    const hostA = randomUUID(),
      locA = randomUUID();
    await db
      .insertInto('servers')
      .values({
        id: hostA,
        name: 'Host A',
        host: 'host-a',
        username: 'ops',
        created_at: 1,
        updated_at: 1,
      })
      .execute();
    await db
      .insertInto('service_log_sources')
      .values({ ...originalLocation, id: locA, server_id: hostA })
      .execute();
    const newer = Date.now() + 10000;
    await db
      .insertInto('service_monitor_events')
      .values(
        Array.from({ length: 21 }, () => ({
          id: randomUUID(),
          location_id: locA,
          kind: 'RUNNING' as const,
          status: 'RUNNING' as const,
          level: 'NORMAL' as const,
          message: 'A',
          created_at: newer,
        })),
      )
      .execute();
    const page = await state.events(monitor, 1, location);
    assert.equal(page.items[0]?.kind, 'MISSING');
    assert.deepEqual(page.items[0]?.instances, [{ id: 'orders.service', name: 'orders.service' }]);
    const next = await state.events(monitor, 1, location, page.nextCursor!);
    assert.notEqual(next.items[0]?.id, page.items[0]?.id);
    assert.equal(next.items[0]?.locationId, location);
    const before = probes.length;
    await state.refresh(monitor, location);
    assert.deepEqual(probes.slice(before), [host]);
    assert.equal((await notifications.unreadCount(b)).unreadCount, 0);
  } finally {
    await state.onModuleDestroy();
    await store.onApplicationShutdown();
  }
}
test('runtime health, fault deduplication, site notices and recovery use the same persisted observations', () =>
  checkState());
test(
  'PostgreSQL runtime monitoring and per-user site notices',
  { skip: !postgresTestUrl },
  async () => withIsolatedPostgres(postgresTestUrl!, checkState),
);
