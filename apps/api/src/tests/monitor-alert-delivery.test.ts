import 'reflect-metadata';
import assert from 'node:assert/strict';
import { test, type TestContext } from 'node:test';
import { DatabaseService } from '../core/database/database.service';
import type { SshService } from '../infrastructure/ssh/ssh.service';
import type { NotificationMailService } from '../modules/notifications/notification-mail.service';
import { NotificationsService } from '../modules/notifications/notifications.service';
import type { ServersService } from '../modules/servers/servers.service';
import { monitorNotices } from '../modules/service-logs/monitor-activity';
import { replaceMonitorLocations } from '../modules/service-logs/service-log-config';
import { ServiceMonitorObservations } from '../modules/service-logs/service-monitor-observations.service';
import { createPostgresTestDatabase, postgresTestUrl } from './helpers/isolated-postgres';

async function fixture(t: TestContext, postgres: boolean) {
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = ':memory:';
  const store = postgres ? await createPostgresTestDatabase(t) : new DatabaseService();
  if (!postgres) {
    await store.onModuleInit();
    t.after(() => store.onApplicationShutdown());
  }
  const db = store.db,
    offline = new Set<string>(),
    failed = new Set<string>(),
    unknown = new Set<string>();
  const ssh = {
    async execute(target: { id: string }, cmd: string) {
      if (offline.has(target.id)) throw Error('fixture host unavailable');
      const unit = cmd.match(/([a-z0-9]+)\.service\b/)?.[1] ?? '';
      if (unknown.has(unit)) return { exitCode: 1, stdout: '' };
      const broken = failed.has(unit);
      return {
        exitCode: 0,
        stdout: 'LoadState=loaded\nActiveState=' + (broken ? 'failed' : 'active'),
      };
    },
  } as unknown as SshService;
  const servers = { get: async (id: string) => ({ id }) } as unknown as ServersService;
  const collector = () => new ServiceMonitorObservations(store, ssh, servers);
  const a = collector(),
    b = collector();
  t.after(async () => {
    await a.onModuleDestroy();
    await b.onModuleDestroy();
  });
  for (const id of ['a', 'b']) {
    await db
      .insertInto('users')
      .values({ id, username: id, password_hash: 'test', created_at: 1, updated_at: 1 })
      .execute();
    await db
      .insertInto('projects')
      .values({ id, name: id, slug: id, created_by: id, created_at: 1, updated_at: 1 })
      .execute();
    await db
      .insertInto('servers')
      .values({ id, name: id, host: id, username: 'test', created_at: 1, updated_at: 1 })
      .execute();
  }
  async function location(host: string, project: string, id: string) {
    await db
      .insertInto('services')
      .values({
        id,
        name: id,
        slug: id,
        project_id: project,
        created_at: 1,
        updated_at: 1,
      })
      .execute();
    await db
      .insertInto('service_monitors')
      .values({
        id,
        name: id,
        project_id: project,
        service_id: id,
        runtime_name: null,
        revision: 1,
      })
      .execute();
    await db
      .insertInto('service_log_sources')
      .values({
        id,
        monitor_id: id,
        project_id: project,
        service_id: id,
        server_id: host,
        type: 'SYSTEMD',
        enabled: 0,
        monitor_enabled: 1,
        alerts_enabled: 1,
        selector_json: JSON.stringify({ kind: 'SYSTEMD_UNIT', unit: id + '.service' }),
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
  }
  async function window(id: string) {
    const now = Date.now();
    await db
      .insertInto('maintenance_windows')
      .values({
        id,
        scope_type: 'SERVER',
        scope_id: 'a',
        scope_name: 'a',
        reason: 'patch',
        starts_at: now - 60000,
        ends_at: now + 60000,
        ended_at: null,
        created_at: now,
      })
      .execute();
    await db
      .insertInto('maintenance_window_servers')
      .values({ window_id: id, server_id: 'a', server_name: 'a' })
      .execute();
  }
  return {
    db,
    offline,
    failed,
    unknown,
    a,
    b,
    location,
    window,
    inbox: new NotificationsService(store, {} as NotificationMailService),
  };
}

for (const postgres of [false, true]) {
  const client = postgres ? 'PostgreSQL' : 'SQLite';
  test(
    client +
      ' merges a host outage across workers, preserves local failures and scopes each notification',
    { skip: postgres && !postgresTestUrl },
    async (t) => {
      const { db, offline, failed, a, b, location, inbox } = await fixture(t, postgres);
      const ids = Array.from({ length: 20 }, (_, i) => 'svc' + i);
      for (const [i, id] of ids.entries()) await location('a', i % 2 ? 'a' : 'b', id);
      await location('b', 'a', 'peer');
      await location('b', 'b', 'service');
      const refreshAll = () => Promise.all(ids.map((id, i) => (i % 2 ? a : b).refresh(id)));
      offline.add('a');
      await refreshAll();
      const notices = await monitorNotices(db, 'a', {});
      assert.equal(notices.length, 1);
      assert.deepEqual(
        notices[0]?.hostIncident?.affectedLocations.map((l) => l.locationId).sort(),
        [...ids].sort(),
      );
      for (const projectId of ['a', 'b']) {
        const scoped = await monitorNotices(db, 'a', { projectId });
        assert.equal(scoped.length, 1);
        assert.equal(scoped[0]?.hostIncident?.affectedLocations.length, 10);
        assert.ok(
          scoped[0]?.hostIncident?.affectedLocations.every((p) => p.projectId === projectId),
        );
      }
      assert.equal((await a.events(ids[0]!, 10)).items[0]?.kind, 'UNREACHABLE');
      await inbox.markRead('a', notices[0]!.id);
      assert.equal((await inbox.unreadCount('a')).unreadCount, 0);
      assert.equal((await inbox.unreadCount('b')).unreadCount, 1);
      await assert.rejects(() => inbox.markRead('b', notices[0]!.id));
      failed.add('service');
      await a.refresh('service');
      offline.add('b');
      await a.refresh('peer');
      const alerts = await monitorNotices(db, 'a', {});
      assert.equal(alerts.length, 3);
      assert.equal(alerts.filter((p) => p.hostIncident).length, 2);
      assert.ok(alerts.find((p) => p.monitorEvent.kind === 'FAILED' && !p.hostIncident));
      offline.delete('a');
      await refreshAll();
      const recovered = await monitorNotices(db, 'a', { level: 'NORMAL' });
      assert.equal(recovered.length, 1);
      assert.equal(recovered[0]?.hostIncident?.affectedLocations.length, 20);
      offline.add('a');
      await a.refresh(ids[0]!);
      const again = await monitorNotices(db, 'a', { level: 'FAILURE' });
      assert.equal(again.length, 4);
      const first = notices[0]!.projectId!;
      await db
        .updateTable('projects')
        .set({ deleted_at: Date.now() })
        .where('id', '=', first)
        .execute();
      const visible = (await monitorNotices(db, 'a', {})).find((n) => n.id === notices[0]!.id);
      assert.equal(visible?.hostIncident?.affectedLocations.length, 10);
      assert.notEqual(visible?.projectId, first);
      const item = visible!.monitorEvent;
      assert.equal((await a.eventContext(item.id)).locationId, item.locationId);
      for (const member of visible!.hostIncident!.affectedLocations) {
        const context = await a.eventContext(member.eventId);
        assert.equal(context.locationId, member.locationId);
        assert.equal(context.monitorId, member.monitorId);
      }
    },
  );

  test(
    client + ' closes a host outage after re-enabled locations confirm connectivity',
    { skip: postgres && !postgresTestUrl },
    async (t) => {
      const { a, db, offline, location } = await fixture(t, postgres);
      const ids = ['one', 'two'];
      offline.add('a');
      for (const id of ids) {
        await location('a', 'a', id);
        await a.refresh(id);
      }
      const failures = () => monitorNotices(db, 'a', { level: 'FAILURE' });
      const recoveries = () => monitorNotices(db, 'a', { level: 'NORMAL' });
      assert.equal((await failures()).length, 1);
      for (const id of ids) {
        const monitor = await db
          .selectFrom('service_monitors')
          .selectAll()
          .where('id', '=', id)
          .executeTakeFirstOrThrow();
        for (const enabled of [false, true]) {
          await db.transaction().execute((tx) =>
            replaceMonitorLocations(tx, monitor, [
              {
                serverId: 'a',
                type: 'SYSTEMD',
                selector: { kind: 'SYSTEMD_UNIT', unit: id + '.service' },
                logsEnabled: false,
                monitorEnabled: enabled,
                alertsEnabled: enabled,
              },
            ]),
          );
        }
      }
      offline.delete('a');
      await a.refresh('one');
      assert.equal((await recoveries()).length, 0);
      await a.refresh('two');
      assert.equal((await recoveries()).length, 1);
      offline.add('a');
      await a.refresh('one');
      await a.refresh('two');
      assert.equal((await failures()).length, 2);
    },
  );

  test(
    client + ' only confirms host recovery once, even when a service remains failed',
    { skip: postgres && !postgresTestUrl },
    async (t) => {
      const { a, b, db, offline, failed, unknown, location } = await fixture(t, postgres);
      await location('a', 'a', 'healthy');
      await location('a', 'a', 'unhealthy');
      offline.add('a');
      await Promise.all([a.refresh('healthy'), b.refresh('unhealthy')]);
      offline.delete('a');
      unknown.add('unhealthy');
      await b.refresh('unhealthy');
      await a.refresh('healthy');
      assert.equal((await monitorNotices(db, 'a', { level: 'NORMAL' })).length, 0);
      unknown.add('healthy');
      await b.refresh('healthy'); // A later service-only failure on the recovered member.
      offline.add('a');
      await a.refresh('unhealthy'); // Unknown never confirmed recovery of this member.
      assert.equal((await monitorNotices(db, 'a', {})).filter((n) => n.hostIncident).length, 1);
      offline.delete('a');
      unknown.delete('unhealthy');
      failed.add('unhealthy');
      await b.refresh('unhealthy');
      await a.refresh('unhealthy');
      const recovery = await monitorNotices(db, 'a', { level: 'NORMAL' });
      assert.equal(recovery.length, 1);
      assert.equal(recovery[0]?.hostIncident?.status, 'RECOVERED');
      const raw = recovery[0]!.monitorEvent;
      const [original] = (await a.events(raw.monitorId, 1, raw.locationId, undefined, raw.id))
        .items;
      assert.equal(original?.kind, 'UNREACHABLE');
      const hostOnly = await db
        .selectFrom('service_monitor_events')
        .select(['id', 'instances_json'])
        .where('kind', '=', 'HOST_RECOVERED')
        .executeTakeFirstOrThrow();
      assert.deepEqual(JSON.parse(hostOnly.instances_json), []);
      await assert.rejects(() => a.eventContext(hostOnly.id));
      assert.equal(recovery[0]?.hostIncident?.affectedLocations.length, 2);
      const problem = await monitorNotices(db, 'a', { level: 'FAILURE' });
      assert.equal(
        problem.filter((n) => n.monitorEvent.kind === 'FAILED' && !n.hostIncident).length,
        1,
      );
      assert.deepEqual((await b.events('unhealthy', 10)).items.map((e) => e.kind).sort(), [
        'FAILED',
        'UNKNOWN',
        'UNREACHABLE',
        'UNREACHABLE',
      ]);
    },
  );

  test(
    client +
      ' keeps maintenance events, waits for all windows to end, and sends only persistent faults',
    { skip: postgres && !postgresTestUrl },
    async (t) => {
      const { db, offline, failed, a, b, location, window } = await fixture(t, postgres);
      for (const id of ['transient', 'persistent', 'network1', 'network2'])
        await location('a', 'a', id);
      await window('group');
      await window('host');
      failed.add('transient');
      failed.add('persistent');
      await a.refresh('transient');
      await a.refresh('persistent');
      failed.delete('transient');
      await a.refresh('transient');
      offline.add('a');
      await a.refresh('network1');
      await b.refresh('network2');
      assert.equal((await monitorNotices(db, 'a', {})).length, 0);
      assert.deepEqual((await a.events('transient', 10)).items.map((e) => e.kind).sort(), [
        'FAILED',
        'RECOVERED',
      ]);
      await db
        .updateTable('maintenance_windows')
        .set({ ended_at: Date.now() })
        .where('id', '=', 'group')
        .execute();
      await a.refresh('network1');
      assert.equal((await monitorNotices(db, 'a', {})).length, 0);
      await db
        .updateTable('maintenance_windows')
        .set({ ends_at: Date.now() })
        .where('id', '=', 'host')
        .execute();
      await Promise.all([b.refresh('network1'), a.refresh('network2'), a.refresh('network1')]);
      await b.refresh('network1');
      let notices = await monitorNotices(db, 'a', {});
      assert.equal(notices.length, 1);
      assert.equal(notices[0]?.hostIncident?.affectedLocations.length, 2);
      offline.delete('a');
      await a.refresh('persistent');
      await b.refresh('persistent');
      await a.refresh('transient');
      notices = await monitorNotices(db, 'a', {});
      assert.equal(notices.length, 2);
      assert.equal(notices.filter((n) => n.monitorEvent.monitorId === 'persistent').length, 1);
      assert.equal(notices.filter((n) => n.monitorEvent.monitorId === 'transient').length, 0);
    },
  );
}
