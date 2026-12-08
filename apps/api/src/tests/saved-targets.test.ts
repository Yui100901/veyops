import 'reflect-metadata';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';
import type { SavedMember } from '../modules/command-center/saved-targets';

async function exercise(url?: string) {
  const password = 'saved-target-tests-password';
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const testing = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = testing.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db;
    const time = { created_at: Date.now(), updated_at: Date.now() };
    const root = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const credential = randomUUID();
    await db
      .insertInto('credentials')
      .values({
        id: credential,
        name: 'fixture',
        type: 'SSH_PASSWORD',
        nonce: 'n',
        auth_tag: 'a',
        ciphertext: 'c',
        created_by: root.id,
        ...time,
      })
      .execute();
    const servers = (labels: string[]) => ({
      id: randomUUID(),
      name: 'fixture-' + randomUUID(),
      host: '127.0.0.1',
      username: 'ops',
      credential_id: credential,
      host_key_fingerprint: 'a'.repeat(64),
      tags_json: JSON.stringify(labels),
      ...time,
    });
    const a = servers(['prod', 'web']),
      b = servers(['prod']),
      c = servers(['prod', 'web']),
      d = servers(['qa']);
    await db.insertInto('servers').values([a, b, c, d]).execute();

    const agent = async (role: 'VIEWER' | 'OPERATOR' | 'ADMIN') => {
      const username = role === 'ADMIN' ? 'root' : randomUUID();
      if (role !== 'ADMIN')
        await db
          .insertInto('users')
          .values({ id: randomUUID(), username, password_hash: root.password_hash, role, ...time })
          .execute();
      const client = request.agent(app.getHttpServer());
      await client.post('/api/v1/auth/login').send({ username, password }).expect(201);
      return client;
    };
    const admin = await agent('ADMIN'),
      owner = await agent('OPERATOR'),
      other = await agent('OPERATOR'),
      viewer = await agent('VIEWER');
    const api = '/api/v1/saved-targets';
    await viewer.get(api).expect(403);
    await owner
      .post(api)
      .send({ name: 'none', excludeServerIds: [c.id] })
      .expect(400);
    const rule = {
      name: 'prod-web',
      tags: ['web', 'prod'],
      includeServerIds: [a.id, d.id],
      excludeServerIds: [c.id],
    };
    const created = (await owner.post(api).send(rule).expect(201)).body.data;
    const ref = { savedTargetId: created.id };
    const preview = async () =>
      (await other.post('/api/v1/commands/preview').send(ref).expect(201)).body.data;
    const run = (hash: string) =>
      other
        .post('/api/v1/commands/execute')
        .send({ ...ref, expectedTargetHash: hash, confirmed: true, command: 'hostname' });
    assert.equal((await other.get(api).expect(200)).body.data.length, 1);
    await other
      .patch(api + '/' + created.id)
      .send({ ...rule, expectedRevision: 1 })
      .expect(403);
    await other.delete(api + '/' + created.id).expect(403);
    await other
      .post('/api/v1/commands/preview')
      .send({ ...ref, serverIds: [b.id] })
      .expect(400);
    await other
      .post('/api/v1/commands/execute')
      .send({ ...ref, confirmed: true, command: 'hostname' })
      .expect(400);
    const first = await preview();
    const ids = (rows: SavedMember[]) => rows.map((s) => s.id).sort();
    assert.deepEqual(ids(first.targets), [a.id, d.id].sort());
    assert.equal(first.savedTarget.confirmedAt, null);
    const firstTask = (await run(first.targetHash).expect(201)).body.data.id;
    const added = servers(['web', 'prod']);
    await db.insertInto('servers').values(added).execute();
    await db.updateTable('servers').set({ is_active: 0 }).where('id', '=', d.id).execute();
    const changed = await preview();
    assert.deepEqual(ids(changed.savedTarget.added), [added.id]);
    assert.deepEqual(ids(changed.savedTarget.removed), [d.id]);
    await run(first.targetHash).expect(409);
    const frozen = (await other.get('/api/v1/tasks/' + firstTask + '/targets').expect(200)).body
      .data;
    assert.deepEqual(
      frozen.map((t: { serverId: string }) => t.serverId).sort(),
      [a.id, d.id].sort(),
    );
    await db
      .updateTable('servers')
      .set({ host_key_fingerprint: 'b'.repeat(64) })
      .where('id', '=', a.id)
      .execute();
    await run(changed.targetHash).expect(409);
    const rechecked = await preview();
    await db
      .updateTable('credentials')
      .set({ status: 'DISABLED' })
      .where('id', '=', credential)
      .execute();
    await run(rechecked.targetHash).expect(400);
    await db
      .updateTable('credentials')
      .set({ status: 'ACTIVE' })
      .where('id', '=', credential)
      .execute();

    const edit = await owner
      .patch(api + '/' + created.id)
      .send({ ...rule, name: 'new name', expectedRevision: 1 })
      .expect(200);
    assert.equal(edit.body.data.revision, 2);
    assert.equal((await preview()).targetHash, rechecked.targetHash);
    await owner
      .patch(api + '/' + created.id)
      .send({ ...rule, excludeServerIds: [b.id, c.id], expectedRevision: 2 })
      .expect(200);
    await run(rechecked.targetHash).expect(409);
    await owner
      .patch(api + '/' + created.id)
      .send({ ...rule, expectedRevision: 1 })
      .expect(409);
    const next = await preview();
    assert.deepEqual(ids(next.savedTarget.removed), [d.id]);
    // A canvas plan shares the same explicitly confirmed roster and baseline as commands.
    const canvas = {
      model: 'FLOW_V2',
      nodes: [
        { id: 'start', type: 'START', name: 'Start' },
        {
          id: 'command',
          type: 'FUNCTION',
          operation: 'SHELL',
          name: 'Inspect',
          shell: { command: 'hostname' },
        },
        { id: 'end', type: 'END', name: 'End' },
      ],
      edges: [
        { from: 'start', to: 'command' },
        { from: 'command', to: 'end' },
      ],
      endpoints: [{ startId: 'start', endId: 'end' }],
      templates: [],
    };
    const plan = (
      await owner.post('/api/v1/operation-plans').send({ name: 'saved hosts', canvas }).expect(201)
    ).body.data;
    const planPath = '/api/v1/operation-plans/' + plan.id;
    const selection = { ...ref, expectedTargetHash: next.targetHash, confirmed: true };
    const prepared = (
      await owner
        .post(planPath + '/preview')
        .send(selection)
        .expect(201)
    ).body.data.graph;
    await owner
      .post(planPath + '/run')
      .send({
        ...selection,
        expectedConfigurationHash: 'f'.repeat(64),
        idempotencyKey: randomUUID(),
      })
      .expect(409);
    assert.deepEqual(ids((await preview()).savedTarget.added), [added.id]);
    const submit = {
      ...selection,
      expectedConfigurationHash: prepared.configurationHash,
      idempotencyKey: randomUUID(),
    };
    const running = (
      await owner
        .post(planPath + '/run')
        .send(submit)
        .expect(201)
    ).body.data;
    assert.deepEqual(
      running.runs.map((run: { serverId: string }) => run.serverId).sort(),
      [a.id, added.id].sort(),
    );
    const confirmedAt = (await preview()).savedTarget.confirmedAt;
    const replay = (
      await owner
        .post(planPath + '/run')
        .send(submit)
        .expect(201)
    ).body.data;
    assert.deepEqual(replay.runs, running.runs);

    const confirmed = await preview();
    assert.equal(confirmed.savedTarget.confirmedAt, confirmedAt);
    assert.deepEqual(confirmed.savedTarget.added, []);
    assert.deepEqual(confirmed.savedTarget.removed, []);
    await db
      .updateTable('servers')
      .set({ is_active: 0 })
      .where('id', 'in', [a.id, added.id])
      .execute();
    const empty = await preview();
    assert.equal(empty.count, 0);
    assert.deepEqual(ids(empty.savedTarget.removed), [a.id, added.id].sort());
    await run(empty.targetHash).expect(400);

    await db
      .insertInto('servers')
      .values(Array.from({ length: 101 }, () => servers(['prod', 'web'])))
      .execute();
    const overflow = await other.post('/api/v1/commands/preview').send(ref).expect(400);
    assert.match(overflow.text, /100/);
    await admin.delete(api + '/' + created.id).expect(200);
    await other.post('/api/v1/commands/preview').send(ref).expect(404);
  } finally {
    await app.close();
  }
}
test('SQLite saved target permissions, membership differences, task freeze and execution checks', () =>
  exercise());
test(
  'PostgreSQL saved target permissions, membership differences, task freeze and execution checks',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, exercise),
);
