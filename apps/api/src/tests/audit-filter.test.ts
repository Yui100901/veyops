import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

async function checkAuditHistory(databaseUrl?: string) {
  Object.assign(process.env, {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    ADMIN_PASSWORD: 'audit-filter-fixture',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
  });
  if (databaseUrl) process.env.DATABASE_URL = databaseUrl;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const server = app.getHttpServer();
    const base = '/api/v1/audit';
    const endpoint = base + '/records';
    const agent = request.agent(server);
    await agent.get(endpoint).expect(401);
    const login = await agent
      .post('/api/v1/auth/login')
      .send({ username: 'root', password: process.env.ADMIN_PASSWORD })
      .expect(201);
    const actorId: string = login.body.data.id;
    const db = app.get(DatabaseService).db;
    await db.updateTable('users').set({ role: 'VIEWER' }).where('id', '=', actorId).execute();
    const seed = {
      actor_type: 'USER',
      user_id: actorId,
      resource_type: 'server',
      resource_id: 'host-alpha',
      action: 'server.update',
      details_json: JSON.stringify({ fixture: 'details-only' }),
      created_at: 12345,
    };
    const ids: string[] = [randomUUID(), randomUUID(), randomUUID()].sort().reverse();
    await db
      .insertInto('audit_logs')
      .values([
        ...ids.map((id) => ({ ...seed, id, action: 'server.test_!%' })),
        { ...seed, id: randomUUID(), created_at: 12346, action: 'server.test_!%' },
        { ...seed, id: randomUUID(), created_at: 12344, action: 'server.test_!%' },
        { ...seed, id: randomUUID(), actor_type: 'SYSTEM', user_id: null, action: 'system.purge' },
      ])
      .execute();
    // Place the matching rows outside the old 200-row window.
    for (let batch = 0; batch < 3; batch++) {
      await db
        .insertInto('audit_logs')
        .values(
          Array.from({ length: 80 }, () => ({
            ...seed,
            id: randomUUID(),
            created_at: 50000,
          })),
        )
        .execute();
    }
    const legacy = (await agent.get(base).expect(200)).body.data;
    assert.equal(legacy.length, 200);
    assert.ok(!legacy.some((entry: { id: string }) => ids.includes(entry.id)));
    const filters = {
      action: 'TEST_!%',
      resourceType: 'SERV',
      resourceId: '-ALPHA',
      actor: 'oOt',
      from: 12345,
      to: 12346,
      actorType: 'USER',
      limit: 2,
    };
    const first = (await agent.get(endpoint).query(filters).expect(200)).body.data;
    assert.deepEqual(
      first.items.map((r: { id: string }) => r.id),
      ids.slice(0, 2),
    );
    assert.ok(first.nextCursor);
    assert.equal(first.items[0].actorName, 'root');
    assert.equal(first.items[0].actorId, actorId);
    assert.ok(!('detail' in first.items[0]));
    await db
      .insertInto('audit_logs')
      .values({ ...seed, id: randomUUID(), created_at: 54321 })
      .execute();
    const second = (
      await agent
        .get(endpoint)
        .query({ ...filters, cursor: first.nextCursor })
        .expect(200)
    ).body.data;
    assert.deepEqual(
      second.items.map((r: { id: string }) => r.id),
      ids.slice(2),
    );
    assert.equal(second.nextCursor, null);
    const actor = (
      await agent
        .get(endpoint)
        .query({ ...filters, actor: actorId.slice(1, -1) })
        .expect(200)
    ).body.data;
    assert.deepEqual(actor, first);
    const all = (await agent.get(endpoint).query({ action: '%', limit: 10 }).expect(200)).body.data;
    assert.equal(all.items.length, 5);
    const system = (
      await agent.get(endpoint).query({ actorType: 'SYSTEM', action: 'system.purge' }).expect(200)
    ).body.data;
    assert.equal(system.items.length, 1);
    assert.equal(system.items[0].actorName, null);
    assert.deepEqual(
      (await agent.get(endpoint).query({ resourceId: 'details-only' }).expect(200)).body.data,
      { items: [], nextCursor: null },
    );
    for (const invalid of [
      { cursor: 'bad' },
      { limit: 201 },
      { from: 3, to: 2 },
      { actorType: 'ALL' },
      { actor: 'x'.repeat(161) },
    ]) {
      await agent.get(endpoint).query(invalid).expect(400);
    }
  } finally {
    await app.close();
  }
}

test('SQLite audit history combines filters before pagination and keeps stable ties', () =>
  checkAuditHistory());
test(
  'PostgreSQL audit history combines filters before pagination and keeps stable ties',
  {
    skip: !postgresTestUrl && 'VEYOPS_TEST_POSTGRES_URL is unset',
  },
  () => withIsolatedPostgres(postgresTestUrl!, checkAuditHistory),
);
