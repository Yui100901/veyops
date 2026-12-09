import 'reflect-metadata';
import assert from 'node:assert/strict';
import test from 'node:test';
import { randomUUID, randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import { setTimeout as delay } from 'node:timers/promises';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { withIsolatedPostgres, postgresTestUrl } from './helpers/isolated-postgres';
import { DockerEngine, EngineError } from '../infrastructure/docker/engine';
const image = 'sha256:' + 'c'.repeat(64);
async function verify(url?: string) {
  const dir = await mkdtemp(join(tmpdir(), 'vey-fleet-http-')),
    password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: join(dir, 'db'),
    DATA_DIR: dir,
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js'),
    { configureApp } = await import('../bootstrap.js'),
    { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js'),
    { DatabaseService } = await import('../core/database/database.service.js'),
    { SshService } = await import('../infrastructure/ssh/ssh.service.js'),
    { ImageInventoryService } = await import('../modules/images/image-inventory.service.js');
  const hostA = randomUUID(),
    hostB = randomUUID(),
    deletes: string[] = [],
    e = new DockerEngine({}, new AbortController().signal);
  const vol = (Name: string) => ({
      Name,
      CreatedAt: '2025-11-01T00:00:00Z',
      Driver: 'local',
      Scope: 'local',
    }),
    dbs: Record<string, unknown> = {
      '/info': { ID: 'engine-a', SystemTime: '2026-01-01T00:00:00Z' },
      '/images/json?all=1': [{ Id: image, Size: 1024, RepoTags: [] }],
      '/volumes': { Volumes: [vol('spare'), vol('protected'), vol('unselected')] },
      '/containers/json?all=1': [],
    };
  e.json = async <T>(path: string) => {
    if (!Object.hasOwn(dbs, path)) throw new EngineError(404);
    return structuredClone(dbs[path]) as T;
  };
  e.stream = async (path, method) => {
    assert.equal(method, 'DELETE');
    deletes.push(path);
    return Readable.from([]) as Awaited<ReturnType<typeof e.stream>>;
  };
  const ssh = {
    withDocker: async (
      t: { id: string },
      _o: unknown,
      run: (e: DockerEngine) => Promise<unknown>,
    ) => {
      if (t.id === hostB) throw Error('offline');
      return run(e);
    },
    execute: async (
      _t: unknown,
      _c: string,
      o: {
        handshake: { onReady(): void };
        interactiveInput: (fn: () => Promise<void>) => Promise<void>;
      },
    ) => {
      o.handshake.onReady();
      await o.interactiveInput(async () => {});
      return { exitCode: 0 };
    },
  };
  const mod = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue(ssh)
    .overrideProvider(ImageInventoryService)
    .useValue({ protectedIds: async () => new Set([image]) })
    .compile();
  const app = mod.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const store = app.get(DatabaseService).db,
      worker = app.get(TaskWorkerService),
      root = await store
        .selectFrom('users')
        .selectAll()
        .where('username', '=', 'root')
        .executeTakeFirstOrThrow(),
      time = { created_at: Date.now(), updated_at: Date.now() },
      cred = randomUUID();
    await store
      .insertInto('credentials')
      .values({
        id: cred,
        name: 'ssh',
        type: 'SSH_PASSWORD',
        nonce: 'n',
        auth_tag: 'a',
        ciphertext: 'c',
        created_by: root.id,
        ...time,
      })
      .execute();
    await store
      .insertInto('servers')
      .values(
        [hostA, hostB].map((id) => ({
          id,
          name: id,
          host: 'fixture',
          username: 'ops',
          credential_id: cred,
          host_key_fingerprint: 'a'.repeat(64),
          ...time,
        })),
      )
      .execute();
    await store
      .insertInto('docker_app_packages')
      .values({
        id: randomUUID(),
        name: 'prior backup',
        summary_json: JSON.stringify({
          engine: 'engine-a',
          images: [],
          volumes: [{ name: 'protected' }],
        }),
        bytes: 128,
        signature: '',
        created_at: Date.now(),
        actor_id: root.id,
      })
      .execute();
    const admin = request.agent(app.getHttpServer()),
      op = request.agent(app.getHttpServer());
    await store
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'op',
        password_hash: root.password_hash,
        role: 'OPERATOR',
        ...time,
      })
      .execute();
    await admin.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    await op.post('/api/v1/auth/login').send({ username: 'op', password }).expect(201);
    const api = '/api/v1/docker-fleet',
      preview = async () =>
        (
          await admin
            .post(api + '/preview')
            .send({
              kind: 'CLEAN',
              servers: [hostA, hostB],
              refs: [],
              platform: 'linux/amd64',
              prefix: '',
              replace: false,
              separate: false,
            })
            .expect(201)
        ).body.data as {
          id: string;
          items: { name: string; status: string; id: string; message: string }[];
        };
    const p = await preview(),
      spare = p.items.find((i) => i.name === 'spare')!,
      keep = p.items.find((i) => i.name === 'protected')!,
      other = p.items.find((i) => i.name === 'unselected')!;
    assert.equal(deletes.length, 0);
    assert.equal(keep.status, 'PROTECTED');
    assert.match(keep.message, /应用备份/);
    assert.match(p.items.find((i) => i.name === image)!.message, /历史产物/);
    assert.equal(p.items.find((i) => i.name === hostB)?.status, 'BLOCKED');
    const select = api + '/' + p.id + '/confirm';
    await op
      .post(select)
      .send({ items: [spare.id], attempt: 0, volumes: true })
      .expect(403);
    await admin
      .post(select)
      .send({ items: [keep.id], attempt: 0, volumes: true })
      .expect(400);
    await admin
      .post(select)
      .send({ items: [spare.id], attempt: 0, volumes: false })
      .expect(400);
    await admin
      .post(api + '/items/' + spare.id + '/protect')
      .send({ pin: true })
      .expect(201);
    assert.match((await preview()).items.find((i) => i.name === 'spare')!.message, /人工保护/);
    await admin
      .post(select)
      .send({ items: [spare.id, other.id], attempt: 0, volumes: true })
      .expect(201);
    await admin
      .post(select)
      .send({ items: [spare.id, other.id], attempt: 0, volumes: true })
      .expect(201);
    const tasks = await store
      .selectFrom('docker_fleet_items')
      .select(['task_id', 'name'])
      .where('batch_id', '=', p.id)
      .where('task_id', 'is not', null)
      .execute();
    assert.equal(tasks.length, 2);
    for (let i = 0; i < 180; i++) {
      await worker.tick();
      const rows = await store
        .selectFrom('tasks')
        .select(['id', 'status', 'error_summary'])
        .where(
          'id',
          'in',
          tasks.map((t) => t.task_id!),
        )
        .execute();
      if (rows.every((r) => r.status === 'SUCCESS')) break;
      assert.ok(
        rows.every((r) => ['PENDING', 'RUNNING', 'SUCCESS'].includes(r.status)),
        JSON.stringify(rows),
      );
      if (i === 179) assert.fail('worker timeout');
      await delay(20);
    }
    const detail = (await admin.get(api + '/' + p.id).expect(200)).body.data;
    assert.equal(detail.items.find((i: { name: string }) => i.name === 'spare').status, 'SKIPPED');
    assert.deepEqual(deletes, ['/volumes/unselected?force=0']);
  } finally {
    await app.close();
    await rm(dir, { recursive: true, force: true });
  }
}
test('SQLite fleet HTTP approvals, backup protections, offline targets and live per-resource checks', () =>
  verify());
test(
  'PostgreSQL fleet HTTP approvals, backup protections, offline targets and live per-resource checks',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
