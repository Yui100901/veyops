import 'reflect-metadata';
import assert from 'node:assert/strict';
import test, { type TestContext } from 'node:test';
import { testGateway } from './helpers/graph-gateway';
import { randomUUID, randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { withIsolatedPostgres, postgresTestUrl } from './helpers/isolated-postgres';
import { DockerEngine, withLocalEngine } from '../infrastructure/docker/engine';
import { DockerResources } from '../infrastructure/docker/resources';
import { cleanupOwned } from '../infrastructure/docker/app-transfer/restore';
import { volumeAccess, getVolume, treeReceipt } from '../infrastructure/docker/app-transfer/volume';
async function verify(t: TestContext, url?: string) {
  const dir = await mkdtemp(join(tmpdir(), 'vey-app-http-')),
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
    { SshService } = await import('../infrastructure/ssh/ssh.service.js');
  const dmTarget = randomUUID();
  const server = randomUUID(),
    id = 'a'.repeat(64),
    img = 'sha256:' + id,
    secret = 'TEST_TOKEN=fixture-secret';
  const rows: Record<string, unknown> = {
    '/info': { ID: 'fixture' },
    '/containers/json?all=1': [{ Id: id, Names: ['/app'], State: 'running', Mounts: [] }],
    ['/containers/' + id + '/json']: {
      Id: id,
      Name: '/app',
      Image: img,
      State: { Running: true, Status: 'running' },
      HostConfig: { NetworkMode: 'bridge' },
      Config: { Env: [secret], Image: 'fixture' },
      NetworkSettings: { Networks: { bridge: {} } },
      Mounts: [],
    },
    '/networks/bridge': { Id: 'bridge', Name: 'bridge', Driver: 'bridge', Internal: false },
    ['/images/' + encodeURIComponent(img) + '/json']: {
      Id: img,
      Os: 'linux',
      Architecture: 'amd64',
    },
  };
  const docker = new DockerEngine({}, new AbortController().signal);
  docker.json = async <T>(path: string) => {
    assert.ok(Object.hasOwn(rows, path), path);
    return rows[path] as T;
  };
  const mod = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue({
      withDocker: async (
        target: { id: string },
        opts: { signal: AbortSignal },
        run: (e: DockerEngine) => Promise<unknown>,
      ) =>
        target.id === dmTarget
          ? withLocalEngine(process.env.TEST_DOCKER_SOCKET!, opts.signal, run)
          : run(docker),
    })
    .compile();
  const app = mod.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const endpoint = await testGateway(
      t,
      app,
      'application-packages',
      process.env.VEYOPS_TEST_TRANSFER_GATEWAY,
    );
    const http = request.agent(endpoint);
    const db = app.get(DatabaseService).db,
      worker = app.get(TaskWorkerService);
    const root = await db
        .selectFrom('users')
        .selectAll()
        .where('username', '=', 'root')
        .executeTakeFirstOrThrow(),
      time = { created_at: Date.now(), updated_at: Date.now() },
      cred = randomUUID();
    await db
      .insertInto('credentials')
      .values({
        id: cred,
        name: 'ci',
        type: 'SSH_PASSWORD',
        nonce: 'n',
        auth_tag: 'a',
        ciphertext: 'c',
        created_by: root.id,
        ...time,
      })
      .execute();
    await db
      .insertInto('servers')
      .values({
        id: server,
        name: 'source',
        host: 'localhost',
        username: 'ops',
        credential_id: cred,
        host_key_fingerprint: id,
        ...time,
      })
      .execute();
    const base = '/api/v1/app-transfers';
    await http.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    const operator = request.agent(endpoint);
    await db
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'operator',
        password_hash: root.password_hash,
        role: 'OPERATOR',
        ...time,
      })
      .execute();
    await operator.post('/api/v1/auth/login').send({ username: 'operator', password }).expect(201);
    const p = (
      await http
        .post(base + '/servers/' + server + '/backup-preview')
        .send({ ids: [id], name: 'CI fixture', volumes: [], offline: false, quiesced: false })
        .expect(201)
    ).body.data;
    assert.ok(p.id);
    assert.ok(!JSON.stringify(p).includes(secret));
    assert.equal((await http.get(base + '/tasks').expect(200)).body.data.length, 0);
    const confirm = base + '/plans/' + p.id + '/confirm';
    await operator.post(confirm).expect(403);
    const [a, b] = await Promise.all([
      http.post(confirm).expect(201),
      http.post(confirm).expect(201),
    ]);
    const taskId = a.body.data.taskId;
    assert.equal(taskId, b.body.data.taskId);
    for (let i = 0; i < 150; i++) {
      await worker.tick();
      const row = await db
        .selectFrom('tasks')
        .select(['status', 'error_summary'])
        .where('id', '=', taskId)
        .executeTakeFirstOrThrow();
      if (row.status === 'SUCCESS') break;
      assert.ok(['RUNNING', 'PENDING'].includes(row.status), JSON.stringify(row));
      if (i === 149) assert.fail('worker timeout');
      await delay(20);
    }
    const pack = (await http.get(base + '/packages').expect(200)).body.data[0];
    assert.ok(pack.id);
    const pkg = base + '/packages/' + pack.id;
    assert.ok(!(await http.get(pkg).expect(200)).text.includes(secret));
    assert.ok(!(await http.get(pkg + '/compose').expect(200)).text.includes(secret));
    assert.equal(
      (await http.get(base + '/tasks?taskId=' + taskId).expect(200)).body.data.length,
      1,
    );
    assert.equal(
      (await http.get(base + '/tasks/' + p.id + '/items').expect(200)).body.data[0].status,
      'REFERENCE',
    );
    // Simulate a terminated worker after a restore preview has been confirmed.
    rows['/info'] = { ID: 'receiver' };
    rows['/containers/json?all=1'] = [];
    rows['/version'] = { Os: 'linux', Arch: 'amd64' };
    rows['/volumes'] = { Volumes: [] };
    rows['/networks'] = [
      { Id: 'bridge', Name: 'bridge', Driver: 'bridge', Internal: false, Scope: 'local' },
    ];
    const opts = { prefix: 'copy', start: false, empty: false, volumeMap: {}, bindMap: {} };
    const restore = (
      await http
        .post(base + '/servers/' + server + '/restore-preview')
        .send({ packageId: pack.id, ...opts })
        .expect(201)
    ).body.data;
    assert.ok(restore.id, JSON.stringify(restore));
    const previous = (await http.post(base + '/plans/' + restore.id + '/confirm').expect(201)).body
      .data.taskId;
    const retry = base + '/tasks/' + restore.id + '/retry-preview';
    await http.post(retry).expect(409);
    await db
      .updateTable('tasks')
      .set({ status: 'NEEDS_ATTENTION' })
      .where('id', '=', previous)
      .execute();
    await operator.post(retry).expect(403);
    rows['/info'] = { ID: 'rotated' };
    await http.post(retry).expect(409);
    rows['/info'] = { ID: 'receiver' };
    rows['/volumes'] = {
      Volumes: [{ Name: 'candidate', Labels: { 'io.veyops.app-transfer': restore.id } }],
    };
    await http.post(retry).expect(409);
    rows['/volumes'] = { Volumes: [], Warnings: ['incomplete inventory'] };
    await http.post(retry).expect(409);
    rows['/volumes'] = { Volumes: [] };
    const replay = (await http.post(retry).expect(201)).body.data;
    assert.ok(replay.id && replay.id !== restore.id);
    assert.ok(replay.actions.some((a: { action: string }) => a.action === '复用固定 ID'));
    const saved = await db
      .selectFrom('docker_app_transfers')
      .selectAll()
      .where('id', '=', replay.id)
      .executeTakeFirstOrThrow();
    assert.equal(saved.package_id, pack.id);
    assert.equal(saved.task_id, null);
    assert.deepEqual(JSON.parse(saved.request_json), {
      kind: 'RESTORE',
      packageId: pack.id,
      options: opts,
      retryOf: restore.id,
    });
    const reconfirm = base + '/plans/' + replay.id + '/confirm';
    const replies = await Promise.all([
      http.post(reconfirm).expect(201),
      http.post(reconfirm).expect(201),
    ]);
    assert.equal(replies[0].body.data.taskId, replies[1].body.data.taskId);
    const key = randomBytes(32).toString('hex');
    await operator
      .post(pkg + '/export')
      .send({ key })
      .expect(403);
    const ticket = (
      await http
        .post(pkg + '/export')
        .send({ key })
        .expect(201)
    ).body.data.ticket;
    const link = pkg + '/download/' + ticket;
    const bytes = (await http.get(link).expect(200)).body as Buffer;
    assert.ok(Buffer.isBuffer(bytes) && !bytes.includes(Buffer.from(secret)));
    await http.get(link).expect(404);
    await http
      .post(base + '/packages/import')
      .set('Content-Type', 'application/octet-stream')
      .set('x-veyops-recovery-key', randomBytes(32).toString('hex'))
      .send(bytes)
      .expect(409);
    await http
      .post(base + '/packages/import')
      .set('Content-Type', 'application/octet-stream')
      .set('x-veyops-recovery-key', key)
      .send(bytes)
      .expect(201);
    assert.equal((await http.get(base + '/packages').expect(200)).body.data.length, 2);
    await operator
      .post(base + '/packages/media-import')
      .attach('media', Buffer.from('invalid'), 'bad.tgz')
      .expect(403);
    const media = process.env.TEST_DM_PLATFORM_MEDIA;
    if (media) {
      await http
        .post(base + '/packages/media-import')
        .attach('media', Buffer.from('invalid'), 'bad.tgz')
        .expect(409);
      const restoredPackage = (
        await http
          .post(base + '/packages/media-import')
          .attach('media', media)
          .expect(201)
      ).body.data;
      const { summary } = (await http.get(base + '/packages/' + restoredPackage.id).expect(200))
        .body.data;
      assert.match(summary.engine, /^dm-v1:/);
      assert.equal(summary.volumes.length, 1);
      assert.equal(summary.volumes[0].archive, undefined);
      const remote = await db
        .selectFrom('servers')
        .selectAll()
        .where('id', '=', server)
        .executeTakeFirstOrThrow();
      await db
        .insertInto('servers')
        .values({ ...remote, id: dmTarget, name: 'dm-target' })
        .execute();
      const dest = base + '/servers/' + dmTarget + '/restore-preview';
      const input = {
        packageId: restoredPackage.id,
        prefix: '',
        start: false,
        empty: false,
        volumeMap: {},
        bindMap: {},
      };
      assert.equal((await http.post(dest).send(input).expect(201)).body.data.id, null);
      const plan = (
        await http
          .post(dest)
          .send({ ...input, empty: true })
          .expect(201)
      ).body.data;
      assert.ok(plan.id, JSON.stringify(plan.blocks));
      const signal = AbortSignal.timeout(120000);
      try {
        const run = (await http.post(base + '/plans/' + plan.id + '/confirm').expect(201)).body.data
          .taskId;
        for (;;) {
          signal.throwIfAborted();
          await worker.tick();
          const item = await db
            .selectFrom('tasks')
            .select(['status', 'error_summary'])
            .where('id', '=', run)
            .executeTakeFirstOrThrow();
          if (item.status === 'SUCCESS') break;
          assert.ok(['PENDING', 'RUNNING'].includes(item.status), JSON.stringify(item));
          await delay(100);
        }
        const items = (await http.get(base + '/tasks/' + plan.id + '/items').expect(200)).body.data;
        assert.ok(
          items.some(
            (i: { kind: string; status: string }) =>
              i.kind === 'volume' && i.status === 'CONFIG_ONLY',
          ),
        );
        await withLocalEngine(process.env.TEST_DOCKER_SOCKET!, signal, async (e) => {
          const api = new DockerResources(e);
          const container = await api.byName<{
            Image: string;
            NetworkSettings: { Networks: Record<string, unknown> };
          }>(summary.containers[0].name);
          assert.ok(container);
          assert.equal(container.Image, summary.images[0].id);
          assert.ok(container.NetworkSettings.Networks[summary.networks[0].name]);
          await volumeAccess(
            e,
            'veyops-move-' + plan.id + '-0',
            container.Image,
            false,
            'helper-' + plan.id,
            async (id, path) => {
              const tree = await treeReceipt(await getVolume(e, id, path), signal);
              assert.equal(tree.files, 0);
              assert.equal(tree.directories, 0);
            },
          );
        });
      } finally {
        await withLocalEngine(process.env.TEST_DOCKER_SOCKET!, AbortSignal.timeout(30000), (e) =>
          cleanupOwned(e, plan.id, async () => {}),
        );
      }
    }
  } finally {
    await app.close();
    t.after(() => rm(dir, { recursive: true, force: true }));
  }
}
test('SQLite API confirms a portable backup once and authorizes one-use encrypted export/import', (t) =>
  verify(t));
test(
  'PostgreSQL API confirms a portable backup once and authorizes one-use encrypted export/import',
  { skip: !postgresTestUrl },
  (t) => withIsolatedPostgres(postgresTestUrl!, (url) => verify(t, url)),
);
