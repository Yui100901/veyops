import 'reflect-metadata';
import assert from 'node:assert/strict';
import test from 'node:test';
import { DatabaseService } from '../core/database/database.service';
import { parseLinuxSample } from '../modules/monitoring/linux-sample';
import {
  capacityNotices,
  readMountCapacity,
  recordMountCapacity,
  saveMountPolicy,
} from '../modules/monitoring/mount-capacity';
import { NotificationsService } from '../modules/notifications/notifications.service';
import type { NotificationMailService } from '../modules/notifications/notification-mail.service';
import { createPostgresTestDatabase, postgresTestUrl } from './helpers/isolated-postgres';

function sample(used: number, total: number, id: number | null) {
  return parseLinuxSample(`@boot
3d086e77-a8b2-4baa-b2b4-e4014957b63e
@uptime
200 12
@cpu
cpu 10 0 8 9 0 0 0 0
@load
0 0 0
@memory
MemTotal: 1000 kB
MemAvailable: 500 kB
SwapTotal: 0 kB
SwapFree: 0 kB
@disk
Filesystem 1024-blocks Used Available Capacity Mounted on
/dev/root 1000 200 750 22% /
/dev/work ${total} ${used} ${total - used - 50} ${Math.ceil((100 * used) / (total - 50))}% /work data
/dev/loop0 100 100 0 100% /snap/test
@mounts
10 8:0 / rw
${id === null ? '' : id + ' 8:1 /work\\040data rw'}
39 7:0 /snap/test ro
@net
eth0: 120 0 0 0 0 0 0 0 120 0
@index
eth0 3`);
}

for (const postgres of [false, true]) {
  test(
    (postgres ? 'PostgreSQL' : 'SQLite') +
      ' capacity reuses mount identities, interrupts forecasts and delivers each transition once',
    { skip: postgres && !postgresTestUrl },
    async (t) => {
      process.env.DATABASE_CLIENT = 'sqlite';
      process.env.DATABASE_PATH = ':memory:';
      const store = postgres ? await createPostgresTestDatabase(t) : new DatabaseService();
      if (!postgres) {
        await store.onModuleInit();
        t.after(() => store.onApplicationShutdown());
      }
      const db = store.db,
        serverId = 'fixture',
        begin = 1_800_000_000_000;
      for (const id of ['ops', 'viewer'])
        await db
          .insertInto('users')
          .values({ id, username: id, password_hash: 'test', created_at: 1, updated_at: 1 })
          .execute();
      await db
        .insertInto('servers')
        .values({
          id: serverId,
          name: 'capacity',
          host: 'fixture',
          username: 'test',
          created_at: 1,
          updated_at: 1,
        })
        .execute();
      const inbox = new NotificationsService(store, {} as NotificationMailService);
      let index = 0,
        at = begin;
      const take = async (used: number, total = 1000, id: number | null = 24, baseline = true) => {
        at = begin + index++ * 600_000;
        await db
          .transaction()
          .execute((tx) =>
            recordMountCapacity(tx, serverId, sample(used, total, id), at, baseline, 600),
          );
        return readMountCapacity(db, { serverId, sampledAt: at, status: 'OK' });
      };
      await take(400);
      await take(405);
      await take(410);
      let overview = await take(415);
      const data = (v: typeof overview) => v.mounts.find((m) => m.mount === '/work data')!;
      assert.equal(data(overview).mountId, '24');
      assert.equal(data(overview).source, '/dev/work');
      assert.equal(data(overview).availableBytes, (1000 - 415 - 50) * 1024);
      assert.equal(data(overview).usedBytes, 415 * 1024);
      assert.equal(data(overview).growthBytes, 15 * 1024);
      assert.equal(data(overview).forecastReason, 'ESTIMATED');
      assert.ok(data(overview).exhaustionAt! > at);
      assert.equal(overview.mounts.find((m) => m.mount === '/snap/test')!.status, 'READ_ONLY');
      await take(415);
      await take(415);
      assert.equal(data(await take(415)).forecastReason, 'NOT_GROWING');
      overview = await take(900, 2000);
      assert.equal(data(overview).growthBytes, null);
      assert.equal(data(overview).forecastReason, 'DISCONTINUITY');
      assert.equal(data(overview).exhaustionAt, null);
      await take(930, 2000);
      assert.equal(data(await take(950, 2000, 42)).growthBytes, null);
      await take(1800, 2000, 42);
      await take(1805, 2000, 42);
      // A failed sample leaves the last observation visible and breaks the next run of readings.
      const stale = await readMountCapacity(db, { serverId, status: 'FAILED', sampledAt: at });
      assert.equal(data(stale).status, 'UNKNOWN');
      assert.equal(data(stale).sampledAt, at);
      assert.equal(data(stale).exhaustionAt, null);
      assert.equal(data(await take(1810, 2000, 42, false)).forecastReason, 'DISCONTINUITY');
      await take(1810, 2000, 42);
      assert.equal((await inbox.unreadCount('ops')).unreadCount, 0);
      overview = await take(1810, 2000, 42);
      assert.equal(data(overview).status, 'LOW');
      await take(1815, 2000, 42);
      const notices = await capacityNotices(db, 'ops', {});
      assert.deepEqual(
        notices.map((e) => [e.capacity.mount, e.capacity.kind]),
        [['/work data', 'LOW']],
      );
      assert.equal((await inbox.list('ops', { level: 'WARNING' })).items[0]!.id, notices[0]!.id);
      await inbox.markRead('ops', notices[0]!.id);
      assert.equal((await inbox.unreadCount('ops')).unreadCount, 0);
      assert.equal((await inbox.unreadCount('viewer')).unreadCount, 1);
      await take(1500, 2000, 42);
      await take(1400, 2000, 42);
      assert.equal((await capacityNotices(db, 'ops', {})).length, 1);
      await take(1300, 2000, 42);
      await take(1250, 2000, 42);
      assert.deepEqual(
        (await capacityNotices(db, 'ops', {})).map((e) => e.capacity.kind),
        ['RECOVERED', 'LOW'],
      );
      assert.equal((await capacityNotices(db, 'ops', { projectId: 'unrelated' })).length, 0);
      await inbox.markRead('ops');
      assert.equal((await inbox.unreadCount('ops')).unreadCount, 0);
      // Existing host maintenance suppresses the transient incident. A sustained low condition
      // is delivered on the first valid observation after the window ends.
      await db
        .transaction()
        .execute((tx) => saveMountPolicy(tx, serverId, { usedPercent: 80, consecutiveSamples: 1 }));
      await db
        .insertInto('maintenance_windows')
        .values({
          id: 'maintenance',
          scope_type: 'SERVER',
          scope_id: serverId,
          scope_name: 'fixture',
          reason: 'fixture',
          starts_at: at,
          ends_at: at + 1_300_000,
          ended_at: null,
          created_at: at,
        })
        .execute();
      await db
        .insertInto('maintenance_window_servers')
        .values({ window_id: 'maintenance', server_id: serverId, server_name: 'fixture' })
        .execute();
      await take(1600, 2000, 42);
      await take(1610, 2000, 42);
      assert.equal((await inbox.unreadCount('ops')).unreadCount, 0);
      await take(1620, 2000, 42);
      assert.equal((await inbox.unreadCount('ops')).unreadCount, 1);
      for (const used of [1621, 1622, 1623, 1624]) {
        const unidentified = data(await take(used, 2000, null));
        assert.equal(unidentified.mountId, null);
        assert.equal(unidentified.status, 'UNKNOWN');
        assert.equal(unidentified.forecastReason, 'INSUFFICIENT');
        assert.equal(unidentified.growthBytes, null);
        assert.equal(unidentified.exhaustionAt, null);
      }
      await take(1630, 2000, 42);
      assert.equal((await inbox.unreadCount('ops')).unreadCount, 1);
    },
  );
}
