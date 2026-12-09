import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import request from 'supertest';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { withIsolatedPostgres, postgresTestUrl } from './helpers/isolated-postgres';
import type { DockerManagement } from '../infrastructure/docker/docker-management.module';

function latch() {
  let resolve!: () => void;
  const promise = new Promise<void>((done) => {
    resolve = done;
  });
  return { resolve, promise };
}

async function verify(url?: string) {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-rerun-'));
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: join(dir, 'test.db'),
    DATA_DIR: dir,
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js'),
    { configureApp } = await import('../bootstrap.js'),
    { DatabaseService } = await import('../core/database/database.service.js'),
    { DockerManagement: provider } =
      await import('../infrastructure/docker/docker-management.module.js');
  const server = randomUUID(),
    originalId = 'a'.repeat(64),
    candidateId = 'b'.repeat(64),
    targetImage = 'sha256:' + 'c'.repeat(64);
  const summary = {
    name: 'app',
    originalId,
    originalImage: targetImage,
    targetImage,
    reference: targetImage,
    engineId: 'engine',
    wasRunning: true,
    restartPolicy: { Name: 'no', MaximumRetryCount: 0 },
    ports: [],
    mounts: [],
    networks: [],
    healthcheck: false,
  };
  const entered = latch(),
    resume = latch();
  let executions = 0,
    restores = 0;
  const docker: Pick<DockerManagement, 'preview' | 'replace' | 'restore'> = {
    preview: async () => ({ summary, fingerprint: 'fixture' }),
    replace: async (_t, _r, save) => {
      executions++;
      await save({ step: 'CUTOVER', candidateId, cutover: true });
      entered.resolve();
      await resume.promise;
      throw Error('simulated broken socket');
    },
    restore: async () => {
      restores++;
      if (restores === 1) throw Error('offline');
      return 'RESTORED_RUNNING';
    },
  };
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(provider)
    .useValue(docker)
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db,
      admin = request.agent(app.getHttpServer()),
      view = request.agent(app.getHttpServer());
    const path = '/api/v1/servers/' + server + '/container-recreations';
    const time = { created_at: Date.now(), updated_at: Date.now() };
    const owner = await db
      .selectFrom('users')
      .selectAll()
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    await db
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'viewer',
        password_hash: owner.password_hash,
        role: 'VIEWER',
        ...time,
      })
      .execute();
    await db
      .insertInto('servers')
      .values({ id: server, name: 'fixture', host: 'fixture.invalid', username: 'u', ...time })
      .execute();
    await admin.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    await view.post('/api/v1/auth/login').send({ username: 'viewer', password }).expect(201);
    await view
      .post(path + '/preview')
      .send({ containerId: originalId })
      .expect(403);
    const preview = async () =>
      (
        await admin
          .post(path + '/preview')
          .send({ containerId: originalId })
          .expect(201)
      ).body.data.id as string;
    const a = await preview(),
      b = await preview();
    const run = (id: string) => admin.post(path + '/' + id + '/execute').send({});
    const started = run(a)
      .expect(201)
      .then((r) => r.body.data);
    await Promise.race([
      entered.promise,
      started.then(() => {
        throw Error('Execution returned before entering the adapter');
      }),
    ]);
    try {
      assert.equal((await run(a).expect(201)).body.data.status, 'RUNNING');
      await run(b).expect(409);
      assert.equal(
        (await admin.post(path + '/' + a + '/recover').expect(201)).body.data.status,
        'RUNNING',
      );
    } finally {
      resume.resolve();
    }
    assert.equal((await started).status, 'NEEDS_RECOVERY');
    await run(b).expect(409);
    assert.equal((await admin.get(path).expect(200)).body.data[0].canRecover, true);
    assert.equal(
      (await admin.post(path + '/' + a + '/recover').expect(201)).body.data.status,
      'RESTORED',
    );
    assert.equal((await run(a).expect(201)).body.data.status, 'RESTORED');
    assert.equal(executions, 1);
    assert.equal(restores, 2);
    const logs = await db
      .selectFrom('audit_logs')
      .selectAll()
      .where('resource_id', '=', server)
      .execute();
    assert.ok(
      logs.some(
        (l) => l.action === 'docker.recreation.result' && l.details_json.includes(candidateId),
      ),
    );
    // Simulate server restart after a claimed operation; active claims never expire into another execution.
    await db
      .updateTable('container_recreations')
      .set({
        status: 'RUNNING',
        step: 'CUTOVER',
        cutover: 1,
        lease: randomUUID(),
        updated_at: Date.now() - 600000,
      })
      .where('id', '=', b)
      .execute();
    assert.equal(
      (await admin.post(path + '/' + b + '/recover').expect(201)).body.data.status,
      'RESTORED',
    );
    assert.equal(executions, 1);
  } finally {
    resume.resolve();
    await app.close();
    await rm(dir, { recursive: true, force: true });
  }
}
test('SQLite container recreation receipts isolate concurrent replacement, retries, authorization and disconnected recovery', () =>
  verify());
test(
  'PostgreSQL container recreation receipts isolate concurrent replacement, retries, authorization and disconnected recovery',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
