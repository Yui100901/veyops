import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';
import { activeMaintenance } from '../modules/service-logs/maintenance-windows';

async function checkWindows(url?: string) {
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: 'window-fixture-password',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db;
    const base = '/api/v1/maintenance-windows';
    const operator = request.agent(app.getHttpServer());
    const viewer = request.agent(app.getHttpServer());
    const owner = await db
      .selectFrom('users')
      .select('password_hash')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const now = Date.now();
    const time = { created_at: now, updated_at: now };
    for (const role of ['VIEWER', 'OPERATOR'] as const) {
      await db
        .insertInto('users')
        .values({ id: randomUUID(), username: role, role, ...owner, ...time })
        .execute();
      await (role === 'VIEWER' ? viewer : operator)
        .post('/api/v1/auth/login')
        .send({ username: role, password: process.env.ADMIN_PASSWORD })
        .expect(201);
    }
    const one = randomUUID(),
      two = randomUUID(),
      group = randomUUID(),
      monitor = randomUUID(),
      location = randomUUID();
    await db
      .insertInto('servers')
      .values(
        [one, two].map((id) => ({ id, name: id, host: '127.0.0.1', username: 'test', ...time })),
      )
      .execute();
    await db
      .insertInto('server_groups')
      .values({ id: group, name: 'batch', created_at: now })
      .execute();
    await db
      .insertInto('server_group_members')
      .values({ group_id: group, server_id: one, created_at: now })
      .execute();
    await db
      .insertInto('service_monitors')
      .values({
        id: monitor,
        name: 'web',
        project_id: null,
        service_id: null,
        runtime_name: null,
        revision: 1,
      })
      .execute();
    await db
      .insertInto('service_log_sources')
      .values({
        id: location,
        monitor_id: monitor,
        server_id: one,
        project_id: null,
        service_id: null,
        type: 'SYSTEMD',
        enabled: 0,
        monitor_enabled: 1,
        alerts_enabled: 1,
        removed_at: null,
        selector_json: '{}',
        read_from: now,
        next_at: now,
        lease: null,
        lease_until: 0,
        attempted_at: null,
        succeeded_at: null,
        error: null,
      })
      .execute();
    const target = { scopeType: 'GROUP', scopeId: group };
    const fields = { reason: 'scheduled upgrade', startsAt: now - 5000, endsAt: now + 3600000 };
    await request(app.getHttpServer()).get(base).expect(401);
    await viewer.get(base).expect(403);
    await viewer
      .post(base + '/preview')
      .send(target)
      .expect(403);
    const preview = async (scope: typeof target) =>
      (
        await operator
          .post(base + '/preview')
          .send(scope)
          .expect(201)
      ).body.data;
    const before = await preview(target);
    assert.deepEqual(before.servers, [{ id: one, name: one }]);
    assert.deepEqual(before.locations, [
      { id: location, monitorId: monitor, monitorName: 'web', serverId: one, type: 'SYSTEMD' },
    ]);
    await db
      .insertInto('server_group_members')
      .values({ group_id: group, server_id: two, created_at: now })
      .execute();
    const create = { ...target, ...fields, revision: before.revision };
    await operator.post(base).send(create).expect(409);
    assert.equal((await db.selectFrom('maintenance_windows').select('id').execute()).length, 0);
    const after = await preview(target);
    const input = { ...create, revision: after.revision };
    await viewer.post(base).send(input).expect(403);
    await operator
      .post(base)
      .send({ ...input, reason: ' ' })
      .expect(400);
    await operator
      .post(base)
      .send({ ...input, endsAt: 0 })
      .expect(400);
    const active = (await operator.post(base).send(input).expect(201)).body.data;
    assert.equal(active.state, 'ACTIVE');
    assert.equal(active.servers.length, 2);
    await db.deleteFrom('server_group_members').where('group_id', '=', group).execute();
    assert.equal(await activeMaintenance(db, two, now), true);
    const single = { scopeType: 'SERVER', scopeId: two };
    const snapshot = await preview(single);
    const overlap = (
      await operator
        .post(base)
        .send({ ...single, ...fields, revision: snapshot.revision })
        .expect(201)
    ).body.data;
    assert.equal(await activeMaintenance(db, one, fields.startsAt - 1), false);
    assert.equal(await activeMaintenance(db, one, fields.startsAt), true);
    assert.equal(await activeMaintenance(db, one, fields.endsAt), false);
    await viewer.post(base + '/' + active.id + '/end').expect(403);
    const end = async (id: string) =>
      (await operator.post(base + '/' + id + '/end').expect(201)).body.data.endedAt;
    const endedAt = await end(active.id);
    assert.equal(await end(active.id), endedAt);
    assert.equal(await activeMaintenance(db, one, endedAt), false);
    assert.equal(await activeMaintenance(db, two, endedAt), true);
    await end(overlap.id);
    assert.equal(await activeMaintenance(db, two, Date.now()), false);
    const scheduled = (
      await operator
        .post(base)
        .send({ ...single, ...fields, startsAt: now + 60_000, revision: snapshot.revision })
        .expect(201)
    ).body.data;
    assert.equal(scheduled.state, 'SCHEDULED');
    assert.equal(await activeMaintenance(db, two, Date.now()), false);
    await end(scheduled.id);
    assert.equal(await activeMaintenance(db, two, scheduled.startsAt), false);
    const list = (await operator.get(base).expect(200)).body.data;
    assert.equal(list.length, 3);
    assert.equal(list.find((w: { id: string }) => w.id === active.id).servers.length, 2);
    assert.equal(
      (
        await db
          .selectFrom('audit_logs')
          .select('id')
          .where('action', '=', 'maintenance_window.end')
          .execute()
      ).length,
      3,
    );
    await operator
      .post(base + '/preview')
      .send({ scopeType: 'SERVER', scopeId: randomUUID() })
      .expect(404);
  } finally {
    await app.close();
  }
}
test('SQLite maintenance API authorizes operators, freezes previewed hosts and respects overlapping windows', () =>
  checkWindows());
test(
  'PostgreSQL maintenance API authorizes operators, freezes previewed hosts and respects overlapping windows',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, checkWindows),
);
