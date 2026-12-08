import 'reflect-metadata';
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { DatabaseService } from '../core/database/database.service';
import type { SshService } from '../infrastructure/ssh/ssh.service';
import { AuditService } from '../modules/audit/audit.service';
import type { ServersService } from '../modules/servers/servers.service';
import { ServiceMonitorsService } from '../modules/service-logs/service-monitors.service';
import { ServiceMonitorObservations } from '../modules/service-logs/service-monitor-observations.service';
import { monitorNotices, monitorEvents } from '../modules/service-logs/monitor-activity';
import { createPostgresTestDatabase, postgresTestUrl } from './helpers/isolated-postgres';

for (const postgres of [false, true]) {
  test(
    (postgres ? 'PostgreSQL' : 'SQLite') +
      ' transfers read and unread host receipts to surviving monitors on deletion',
    { skip: postgres && !postgresTestUrl },
    async (t) => {
      process.env.DATABASE_CLIENT = 'sqlite';
      process.env.DATABASE_PATH = ':memory:';
      const store = postgres ? await createPostgresTestDatabase(t) : new DatabaseService();
      if (!postgres) {
        await store.onModuleInit();
        t.after(() => store.onApplicationShutdown());
      }
      const db = store.db;
      const user = 'operator',
        host = 'host';
      const dates = { created_at: 1, updated_at: 1 };
      await db
        .insertInto('users')
        .values({ id: user, username: user, password_hash: 'fixture', ...dates })
        .execute();
      await db
        .insertInto('servers')
        .values({ id: host, name: host, host, username: user, ...dates })
        .execute();
      let offline = true;
      const ssh = {
        async execute() {
          if (offline) throw Error('host unavailable');
          return { exitCode: 0, stdout: 'LoadState=loaded\nActiveState=active' };
        },
      } as unknown as SshService;
      const observations = new ServiceMonitorObservations(store, ssh, {
        get: async () => ({ id: host }),
      } as unknown as ServersService);
      const monitors = new ServiceMonitorsService(store, new AuditService(store), observations);
      t.after(() => observations.onModuleDestroy());
      async function add(name: string) {
        const monitor = await monitors.save(
          {
            name,
            locations: [
              {
                serverId: host,
                type: 'SYSTEMD',
                selector: { kind: 'SYSTEMD_UNIT', unit: name + '.service' },
                logsEnabled: false,
                monitorEnabled: true,
                alertsEnabled: true,
              },
            ],
          },
          user,
        );
        return monitor.id;
      }
      const first = await add('first'),
        second = await add('second'),
        third = await add('third');
      const inbox = () => monitorNotices(db, user, {});
      await observations.refresh(first);
      await observations.refresh(second);
      offline = false;
      await observations.refresh(second);
      await observations.refresh(first);
      assert.equal((await inbox()).length, 2);
      await db
        .updateTable('service_monitor_notices')
        .set({ read_at: 123 })
        .where('user_id', '=', user)
        .execute();

      offline = true;
      await observations.refresh(first);
      await observations.refresh(second);
      const identity = async () =>
        (await inbox()).map((n) => [n.id, n.readAt, n.createdAt, n.status]).sort();
      const before = await identity();
      assert.equal(before.length, 3);
      // A concurrent sample on a third location must join the same incident in either order.
      await Promise.all([monitors.remove(first, user), observations.refresh(third)]);
      assert.deepEqual(await identity(), before);
      for (const item of (await inbox()).filter((i) => i.readAt !== null))
        assert.deepEqual(
          item.hostIncident?.affectedLocations.map((x) => x.monitorId),
          [second],
        );
      const raw = await monitorEvents(db, 20, second);
      assert.equal(raw.filter((e) => e.kind === 'RECOVERED').length, 1);
      // The next poll keeps the transferred incident unchanged.
      await observations.refresh(third);
      assert.deepEqual(await identity(), before);
      const active = (await inbox()).find((i) => i.readAt === null);
      assert.deepEqual(
        new Set(active?.hostIncident?.affectedLocations.map((x) => x.monitorId)),
        new Set([second, third]),
      );
      await monitors.remove(second, user);
      assert.deepEqual(
        (await inbox()).map((i) => i.id),
        [active!.id],
      );
      await monitors.remove(third, user);
      assert.deepEqual(await inbox(), []);
      assert.equal(
        (await db.selectFrom('service_monitor_host_outages').select('server_id').execute()).length,
        0,
      );
    },
  );
}
