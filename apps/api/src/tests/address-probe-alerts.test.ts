import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { NotFoundException } from '@nestjs/common';
import { DatabaseService } from '../core/database/database.service';
import { NotificationsService } from '../modules/notifications/notifications.service';
import type { NotificationMailService } from '../modules/notifications/notification-mail.service';
import { recordAddressProbeAlerts } from '../modules/notifications/address-probe-alerts';
import { createPostgresTestDatabase, postgresTestUrl } from './helpers/isolated-postgres';

for (const postgres of [false, true]) {
  test(
    (postgres ? 'PostgreSQL' : 'SQLite') +
      ' address alerts preserve scoped receipts, thresholds and maintenance recovery',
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
      const inbox = new NotificationsService(store, {} as NotificationMailService);
      const operator = randomUUID(),
        viewer = randomUUID(),
        disabled = randomUUID();
      const project = randomUUID(),
        service = randomUUID(),
        primary = randomUUID(),
        docs = randomUUID(),
        remote = randomUUID(),
        host = randomUUID();
      const base = 1_800_000_000_000,
        day = 86_400_000;
      const times = { created_at: base, updated_at: base };
      for (const [id, role] of [
        [operator, 'OPERATOR'],
        [viewer, 'VIEWER'],
        [disabled, 'VIEWER'],
      ] as const) {
        await db
          .insertInto('users')
          .values({
            id,
            username: id,
            password_hash: 'fixture',
            role,
            status: id === disabled ? 'DISABLED' : 'ACTIVE',
            ...times,
          })
          .execute();
      }
      await db
        .insertInto('projects')
        .values({ id: project, name: 'Catalog', slug: 'catalog', created_by: operator, ...times })
        .execute();
      await db
        .insertInto('services')
        .values({ id: service, name: 'API', slug: 'api', project_id: project, ...times })
        .execute();
      await db
        .insertInto('service_addresses')
        .values(
          [primary, docs, remote].map((id, i) => ({
            id,
            name: 'entry' + i,
            url: 'https://fixture.test/' + i,
            position: i,
            service_id: service,
          })),
        )
        .execute();
      type Input = Parameters<typeof recordAddressProbeAlerts>[1];
      const sample = (
        addressId: string,
        offset: number,
        outcome: Input['outcome'],
        opts: Partial<Input> = {},
      ) => {
        const data: Input = {
          addressId,
          revision: 1,
          projectId: project,
          serviceId: service,
          addressName: 'entry' + [primary, docs, remote].findIndex((id) => id === addressId),
          locationServerId: addressId === remote ? host : null,
          locationName: addressId === remote ? 'target' : '管理端',
          checkedAt: base + offset,
          outcome,
          failureThreshold: 3,
          certificateWarningDays: 30,
          certificateExpiresAt: null,
          httpStatus: outcome === 'FAILED' ? 502 : outcome === 'HEALTHY' ? 200 : null,
          ...opts,
        };
        return db.transaction().execute((tx) => recordAddressProbeAlerts(tx, data));
      };
      // Only confirmed consecutive endpoint failures count. The parallel duplicate is one physical observation.
      await sample(primary, 1, 'FAILED');
      await sample(primary, 2, 'FAILED');
      await sample(primary, 3, 'UNKNOWN');
      await sample(primary, 4, 'FAILED');
      await sample(primary, 5, 'FAILED');
      await sample(docs, 5, 'HEALTHY');
      assert.equal((await inbox.unreadCount(operator)).unreadCount, 0);
      await Promise.all([sample(primary, 6, 'FAILED'), sample(primary, 6, 'FAILED')]);
      await sample(primary, 7, 'FAILED');
      await sample(primary, 8, 'UNKNOWN');
      await sample(primary, 9, 'HEALTHY');
      await sample(primary, 10, 'HEALTHY');
      const notices = async () =>
        (await inbox.list(viewer, { projectId: project })).items.filter((n) => 'addressProbe' in n);
      let items = await notices();
      assert.deepEqual(
        items.map((n) => n.status),
        ['RECOVERY', 'FAILURE'],
      );
      assert.deepEqual(
        items.map((n) => n.addressProbe.firstFailureAt),
        [base + 4, base + 4],
      );
      assert.equal(items[1].addressProbe.httpStatus, 502);
      assert.equal((await inbox.unreadCount(disabled)).unreadCount, 0);
      await assert.rejects(inbox.markRead(operator, items[0].id), NotFoundException);
      await inbox.markRead(viewer, items[1].id);
      assert.equal((await inbox.unreadCount(viewer)).unreadCount, 1);
      assert.equal((await inbox.unreadCount(operator)).unreadCount, 2);
      assert.equal(
        (await inbox.list(viewer, { level: 'FAILURE', unread: 'false' })).items.length,
        1,
      );

      const window = async (ends: number) => {
        const id = randomUUID();
        await db
          .insertInto('maintenance_windows')
          .values({
            id,
            scope_type: 'SERVER',
            scope_id: host,
            scope_name: 'target',
            reason: 'upgrade',
            starts_at: base + 16,
            ends_at: base + ends,
            ended_at: null,
            created_at: base,
          })
          .execute();
        await db
          .insertInto('maintenance_window_servers')
          .values({ window_id: id, server_id: host, server_name: 'target' })
          .execute();
      };
      await window(30);
      await window(36);
      const expires = base + 10 * day;
      await sample(remote, 18, 'FAILED', { certificateExpiresAt: expires });
      await sample(remote, 19, 'FAILED', { certificateExpiresAt: expires });
      await sample(remote, 20, 'FAILED', { certificateExpiresAt: expires });
      await sample(remote, 32, 'FAILED', { certificateExpiresAt: expires });
      await sample(docs, 25, 'HEALTHY', { certificateExpiresAt: expires });
      await sample(docs, 26, 'HEALTHY', { certificateExpiresAt: expires });
      assert.deepEqual(
        (await notices()).map((n) => n.addressProbe.addressId),
        [docs, primary, primary],
      );
      await sample(remote, 38, 'FAILED', { certificateExpiresAt: expires });
      await sample(remote, 39, 'FAILED', { certificateExpiresAt: expires });
      await sample(remote, 40, 'HEALTHY', { certificateExpiresAt: expires });
      items = await notices();
      const local = items.filter((n) => n.addressProbe.addressId === remote);
      assert.deepEqual(local.map((n) => n.status).sort(), [
        'CERTIFICATE_EXPIRING',
        'FAILURE',
        'RECOVERY',
      ]);
      assert.equal(
        local.find((n) => n.status === 'FAILURE')?.addressProbe.firstFailureAt,
        base + 18,
      );
      // Renewal leaves the warning period, then the replacement certificate can raise one new warning.
      await sample(docs, 50, 'HEALTHY', { certificateExpiresAt: base + 90 * day });
      await sample(docs, 70 * day, 'HEALTHY', { certificateExpiresAt: base + 90 * day });
      await sample(docs, 71 * day, 'HEALTHY', { certificateExpiresAt: base + 90 * day });
      assert.equal((await notices()).filter((n) => n.addressProbe.addressId === docs).length, 2);
      // New version starts with a fresh streak. An older config arriving late cannot notify.
      await sample(primary, 61, 'FAILED', { revision: 2 });
      await sample(primary, 62, 'FAILED', { revision: 2 });
      await sample(primary, 63, 'FAILED', { revision: 1, failureThreshold: 1 });
      assert.equal((await notices()).filter((n) => n.addressProbe.revision === 2).length, 0);
      await sample(primary, 64, 'FAILED', { revision: 2 });
      assert.equal((await notices()).filter((n) => n.addressProbe.revision === 2).length, 1);
      await inbox.markRead(viewer);
      assert.equal((await inbox.unreadCount(viewer)).unreadCount, 0);
      assert.ok((await inbox.unreadCount(operator)).unreadCount > 0);
      await db
        .updateTable('services')
        .set({ archived_at: base + 100 })
        .where('id', '=', service)
        .execute();
      assert.equal((await inbox.list(operator, {})).items.length, 0);
      assert.equal((await inbox.unreadCount(operator)).unreadCount, 0);
    },
  );
}
