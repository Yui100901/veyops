import 'reflect-metadata';
import assert from 'node:assert/strict';
import { createHash, generateKeyPairSync, randomBytes, randomUUID } from 'node:crypto';
import type { AddressInfo } from 'node:net';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { once } from 'node:events';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { setTimeout as pause } from 'node:timers/promises';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import { Server, utils, type Connection } from 'ssh2';

test('eight SSH outcomes persist and only selected exceptions enter a separately confirmed command', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-outcomes-'));
  const password = randomUUID();
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(dir, 'test.db'),
    DATA_DIR: dir,
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js');
  const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  await app.init();

  const key = generateKeyPairSync('rsa', { modulusLength: 2048 })
    .privateKey.export({ type: 'pkcs1', format: 'pem' })
    .toString();
  const parsed = utils.parseKey(key);
  if (parsed instanceof Error) throw parsed;
  const fingerprint = createHash('sha256').update(parsed.getPublicSSH()).digest('hex');
  const clients = new Set<Connection>();
  const calls: string[] = [];
  const listener = new Server({ hostKeys: [key] }, (client) => {
    clients.add(client);
    client.on('error', () => undefined);
    client.on('close', () => clients.delete(client));
    let user = '';
    client.on('authentication', (auth) => {
      if (auth.method !== 'password' || auth.password !== password) return auth.reject();
      user = auth.username;
      auth.accept();
    });
    client.on('ready', () =>
      client.on('session', (accept) => {
        const session = accept();
        session.on('exec', (acceptCommand) => {
          const stream = acceptCommand();
          stream.on('error', () => undefined);
          calls.push(user);
          stream.write('evidence-' + user + '\nevidence-' + user + '\n');
          if (user === 'host-7') return stream.close();
          stream.exit(user === 'host-6' ? 17 : 0);
          stream.end();
        });
      }),
    );
  });
  listener.listen(0, '127.0.0.1');
  await once(listener, 'listening');
  t.after(async () => {
    for (const c of clients) c.end();
    await new Promise<void>((resolve) => listener.close(() => resolve()));
    await app.close();
    await rm(dir, { recursive: true, force: true });
  });
  const port = (listener.address() as AddressInfo).port;
  // Reserve a second port for the two refused connections, then release it.
  const { createServer } = await import('node:net');
  const offline = createServer();
  offline.listen(0, '127.0.0.1');
  await once(offline, 'listening');
  const offlinePort = (offline.address() as AddressInfo).port;
  await new Promise<void>((resolve) => offline.close(() => resolve()));

  const db = app.get(DatabaseService).db;
  const api = request.agent(app.getHttpServer());
  const login = { username: 'root', password };
  await api.post('/api/v1/auth/login').send(login).expect(201);
  const credential = (
    await api
      .post('/api/v1/credentials')
      .send({ name: 'ssh', type: 'SSH_PASSWORD', secret: { password } })
      .expect(201)
  ).body.data;
  const hosts = Array.from({ length: 8 }, (_, i) => ({
    id: randomUUID(),
    name: 'host-' + i,
    host: '127.0.0.1',
    username: 'host-' + i,
    port: [4, 5].includes(i) ? offlinePort : port,
    credential_id: credential.id,
    host_key_fingerprint: fingerprint,
    created_at: Date.now(),
    updated_at: Date.now(),
  }));
  await db.insertInto('servers').values(hosts).execute();
  const execute = '/api/v1/commands/execute',
    preview = '/api/v1/commands/preview';
  const original = (
    await api
      .post(execute)
      .send({
        confirmed: true,
        command: 'inspect',
        serverIds: hosts.map((h) => h.id),
        maxParallel: 2,
        failurePolicy: 'STOP',
      })
      .expect(201)
  ).body.data.id;
  const path = '/api/v1/tasks/' + original;
  const saved = await db
    .selectFrom('tasks')
    .select('payload_json')
    .where('id', '=', original)
    .executeTakeFirstOrThrow();
  assert.equal(JSON.parse(saved.payload_json).failurePolicy, 'CONTINUE');
  await app.get(TaskWorkerService).tick();
  for (let i = 0; i < 250; i++) {
    const status = (await api.get(path).expect(200)).body.data.status;
    if (status === 'NEEDS_ATTENTION') break;
    if (i === 249) assert.fail('unexpected final task state: ' + status);
    await pause(40);
  }
  const rows = (await api.get(path + '/targets').expect(200)).body.data;
  assert.deepEqual(
    rows.map((r: { status: string }) => r.status),
    ['SUCCESS', 'SUCCESS', 'SUCCESS', 'SUCCESS', 'FAILED', 'FAILED', 'FAILED', 'NEEDS_ATTENTION'],
  );
  assert.deepEqual(
    rows.slice(4, 6).map((r: { sshFailure: string }) => r.sshFailure),
    ['CONNECTION', 'CONNECTION'],
  );
  assert.equal(rows[6].exitCode, 17);
  assert.equal(rows[7].exitCode, null);
  const log = (await api.get(path + '/targets/' + rows[6].id + '/logs').expect(200)).body.data
    .content;
  assert.match(log, /evidence-host-6/);
  assert.doesNotMatch(log, /evidence-host-7/);
  const selected = { sourceTaskId: original, serverIds: hosts.slice(4, 6).map((h) => h.id) };
  const fresh = (await api.post(preview).send(selected).expect(201)).body.data;
  assert.deepEqual(
    fresh.targets.map((r: { id: string }) => r.id),
    selected.serverIds,
  );
  const follow = {
    ...selected,
    confirmed: true,
    confirmationId: randomUUID(),
    command: 'fresh command',
    expectedTargetHash: fresh.targetHash,
  };
  await api
    .post(execute)
    .send({ ...follow, expectedTargetHash: undefined })
    .expect(400);
  await api
    .post(preview)
    .send({ ...selected, serverIds: [hosts[0].id] })
    .expect(400);
  const operator = { username: 'other', password: randomUUID(), role: 'OPERATOR' };
  await api.post('/api/v1/users').send(operator).expect(201);
  const other = request.agent(app.getHttpServer());
  await other
    .post('/api/v1/auth/login')
    .send({ username: operator.username, password: operator.password })
    .expect(201);
  await other.post(preview).send(selected).expect(403);
  await other.post(execute).send(follow).expect(403);

  const host = () => db.updateTable('servers').where('id', '=', selected.serverIds[0]);
  await host().set({ is_active: 0 }).execute();
  await api.post(execute).send(follow).expect(400);
  await host()
    .set({ is_active: 1, host_key_fingerprint: '0'.repeat(64) })
    .execute();
  await api.post(preview).send(selected).expect(409);
  await api.post(execute).send(follow).expect(409);
  await host().set({ host_key_fingerprint: fingerprint }).execute();
  assert.equal((await db.selectFrom('tasks').select('id').execute()).length, 1);
  const [firstConfirmation, concurrentRetry] = await Promise.all([
    api.post(execute).send(follow).expect(201),
    api.post(execute).send(follow).expect(201),
  ]);
  const next = firstConfirmation.body.data;
  assert.equal(concurrentRetry.body.data.id, next.id);
  assert.notEqual(next.id, original);
  assert.equal(next.sourceTaskId, original);
  assert.deepEqual(
    (await api.get('/api/v1/tasks/' + next.id + '/targets').expect(200)).body.data.map(
      (r: { serverId: string }) => r.serverId,
    ),
    selected.serverIds,
  );
  assert.deepEqual((await api.get(path + '/targets').expect(200)).body.data, rows);
  // A lost response can be recovered even after target eligibility changes.
  await host().set({ is_active: 0 }).execute();
  assert.equal((await api.post(execute).send(follow).expect(201)).body.data.id, next.id);
  await api
    .post(execute)
    .send({ ...follow, command: 'different command' })
    .expect(409);
  await api
    .post(execute)
    .send({ ...follow, serverIds: [selected.serverIds[0]] })
    .expect(409);
  await api
    .post(execute)
    .send({ ...follow, sourceTaskId: next.id })
    .expect(409);
  await other.post(execute).send(follow).expect(403);
  await api
    .post(execute)
    .send({ ...follow, confirmationId: randomUUID() })
    .expect(400);
  assert.equal((await db.selectFrom('tasks').select('id').execute()).length, 2);
  assert.equal(
    (
      await db
        .selectFrom('audit_logs')
        .select('id')
        .where('action', '=', 'command.execute')
        .where('resource_id', '=', next.id)
        .execute()
    ).length,
    1,
  );
  await host().set({ is_active: 1 }).execute();
  const separate = (
    await api
      .post(execute)
      .send({ ...follow, confirmationId: randomUUID() })
      .expect(201)
  ).body.data;
  assert.notEqual(separate.id, next.id);
  assert.deepEqual(calls.sort(), ['host-0', 'host-1', 'host-2', 'host-3', 'host-6', 'host-7']);
});
