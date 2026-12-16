import 'reflect-metadata';
import assert from 'node:assert/strict';
import test, { type TestContext } from 'node:test';
import { testGateway } from './helpers/graph-gateway';
import { randomUUID, randomBytes, createHash } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import { once } from 'node:events';
import { createServer } from 'node:http';
import { createConnection, type AddressInfo } from 'node:net';
import { Server, utils } from 'ssh2';
import { setTimeout as delay } from 'node:timers/promises';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { withIsolatedPostgres, postgresTestUrl } from './helpers/isolated-postgres';
import { DockerEngine, EngineError } from '../infrastructure/docker/engine';
const image = 'sha256:' + 'c'.repeat(64);
async function verify(t: TestContext, url?: string) {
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
    { CredentialsService } = await import('../modules/credentials/credentials.service.js'),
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
  const daemon = createServer((req, res) => {
    const path = req.url?.replace(/^\/v1\.\d+/, '');
    res.setHeader('Content-Type', 'application/json');
    if (path === '/_ping') {
      res.setHeader('API-Version', '1.49');
      return res.end('OK');
    }
    if (path === '/info') return res.end(JSON.stringify(dbs[path]));
    if (path === '/volumes/spare') return res.end(JSON.stringify(vol('spare')));
    res.writeHead(404).end();
  });
  daemon.listen(0, '127.0.0.1');
  await once(daemon, 'listening');
  t.after(() => {
    daemon.closeAllConnections();
    daemon.close();
  });
  // ssh2 1.17 can truncate a leading zero in an Ed25519 public key.
  const key = utils.generateKeyPairSync('ecdsa', { bits: 256 });
  const sshd = new Server({ hostKeys: [key.private] }, (client) => {
    client.on('error', () => {});
    client.on('authentication', (a) =>
      a.method === 'password' && a.password === password ? a.accept() : a.reject(['password']),
    );
    client.on('session', (accept) =>
      accept().on('exec', (open, reject, command) => {
        if (!command.command.includes('echo VEYOPS_IMAGE_LOCKED')) return reject();
        const channel = open();
        channel.write('VEYOPS_IMAGE_LOCKED\n');
        channel.once('data', (data: Buffer) => {
          channel.exit(data.toString() === 'release\n' ? 0 : 1);
          channel.end();
        });
      }),
    );
    client.on('openssh.streamlocal', (open, reject, info) => {
      if (info.socketPath !== '/var/run/docker.sock') return reject();
      const channel = open(),
        peer = createConnection((daemon.address() as AddressInfo).port, '127.0.0.1');
      peer.on('error', () => channel.destroy());
      channel.on('error', () => peer.destroy());
      channel.on('close', () => peer.destroy());
      peer.pipe(channel).pipe(peer);
    });
  });
  sshd.listen(0, '127.0.0.1');
  await once(sshd, 'listening');
  t.after(() => {
    sshd.close();
  });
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
  async function boot() {
    const mod = await Test.createTestingModule({ imports: [AppModule] })
      .overrideProvider(SshService)
      .useValue(ssh)
      .overrideProvider(ImageInventoryService)
      .useValue({ protectedIds: async () => new Set([image]) })
      .compile();
    const app = mod.createNestApplication<NestExpressApplication>({ logger: false });
    configureApp(app);
    await app.init();
    return app;
  }
  let app = await boot();
  const fetchOriginal = global.fetch;
  try {
    const store = app.get(DatabaseService).db,
      worker = app.get(TaskWorkerService),
      root = await store
        .selectFrom('users')
        .selectAll()
        .where('username', '=', 'root')
        .executeTakeFirstOrThrow(),
      time = { created_at: Date.now(), updated_at: Date.now() },
      cred = (
        await app
          .get(CredentialsService)
          .create({ name: 'ssh', type: 'SSH_PASSWORD', secret: { password } }, root.id)
      ).id;
    await store
      .insertInto('servers')
      .values(
        [hostA, hostB].map((id) => ({
          id,
          name: id,
          host: '127.0.0.1',
          port: (sshd.address() as AddressInfo).port,
          username: 'ops',
          credential_id: cred,
          host_key_fingerprint: createHash('sha256')
            .update(Buffer.from(key.public.split(' ')[1]!, 'base64'))
            .digest('hex'),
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
    const gateway = () =>
      testGateway(t, app, 'fleet-submissions', process.env.VEYOPS_TEST_FLEET_GATEWAY);
    const server = await gateway();
    const admin = request.agent(server),
      op = request.agent(server);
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
    const registry = randomUUID(),
      asset = JSON.stringify({ schemaVersion: 2, config: { digest: image }, layers: [] }),
      manifest = 'sha256:' + createHash('sha256').update(asset).digest('hex');
    let revision = 1,
      otherRevision = 1;
    global.fetch = async (input) =>
      new Response(
        String(input).endsWith('/v1')
          ? JSON.stringify({
              schemaVersion: 2,
              revision: String(input).includes('/team/other/') ? otherRevision : revision,
              manifests: [{ digest: manifest, platform: { os: 'linux', architecture: 'amd64' } }],
            })
          : asset,
      );
    await store
      .insertInto('registries')
      .values({ id: registry, name: 'test', registry_url: 'registry.test', created_at: Date.now() })
      .execute();
    dbs['/version'] = { Os: 'linux', Arch: 'amd64' };
    dbs['/images/' + encodeURIComponent('registry.test/team/app:v1') + '/json'] = {
      Id: image,
      Os: 'linux',
      Architecture: 'amd64',
    };
    dbs['/images/' + encodeURIComponent('registry.test/team/other:v1') + '/json'] =
      dbs['/images/' + encodeURIComponent('registry.test/team/app:v1') + '/json'];
    const job = (
      await admin
        .post(api + '/preview')
        .send({
          kind: 'SYNC',
          sourceRegistry: registry,
          servers: [hostA],
          refs: ['team/app:v1', 'team/app:v1', 'team/other:v1'],
          platform: 'linux/amd64',
          prefix: '',
          replace: false,
          separate: false,
        })
        .expect(201)
    ).body.data;
    assert.equal(job.items.length, 2);
    assert.equal(job.items[0].status, 'READY');
    const [appItem, otherItem] = job.items;
    assert.equal(otherItem.name, 'team/other:v1');
    const confirmBatch = async (
      client: typeof admin,
      attempt: number,
      expected: string,
      items: string[] = [appItem.id],
      failedOnly = false,
    ) => {
      await client
        .post(api + '/' + job.id + '/confirm')
        .send({ items, attempt, volumes: false, failedOnly })
        .expect(201);
      for (let i = 0; i < 180; i++) {
        await app.get(TaskWorkerService).tick();
        const rows = (await client.get(api + '/' + job.id).expect(200)).body.data.items as {
          id: string;
          taskStatus: string;
          status: string;
          message: string;
          digest: string;
          task_id: string;
        }[];
        const result = rows.find((i) => i.id === items[0])!;
        if (
          rows
            .filter((i) => items.includes(i.id))
            .every((i) => ['SUCCESS', 'FAILED'].includes(i.taskStatus))
        ) {
          assert.equal(result.status, expected, result.message);
          return result;
        }
        await delay(20);
      }
      throw Error('sync worker timeout');
    };
    otherRevision++;
    const first = await confirmBatch(admin, 0, 'DONE', [appItem.id, otherItem.id]);
    assert.equal(first.digest, manifest);
    otherRevision--;
    const confirmPath = api + '/' + job.id + '/confirm';
    await admin
      .post(confirmPath)
      .send({ items: [appItem.id, otherItem.id], attempt: 1, volumes: false, failedOnly: true })
      .expect(409);
    await confirmBatch(admin, 1, 'DONE', [otherItem.id], true);
    await admin
      .post(confirmPath)
      .send({ items: [otherItem.id], attempt: 1, volumes: false, failedOnly: true })
      .expect(201);
    await admin
      .post(confirmPath)
      .send({ items: [otherItem.id], attempt: 1, volumes: false })
      .expect(409);
    const untouched = (await admin.get(api + '/' + job.id).expect(200)).body.data.items.find(
      (i: { id: string }) => i.id === appItem.id,
    );
    assert.equal(untouched.task_id, first.task_id);
    assert.equal(untouched.attempt, 1);
    await app.close();
    app = await boot();
    const fixtureFetch = global.fetch;
    global.fetch = fetchOriginal;
    const resumed = request.agent(await gateway());
    global.fetch = fixtureFetch;
    await resumed.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    assert.match((await confirmBatch(resumed, 2, 'DONE')).message, /无需重复传输/);
    revision++;
    assert.match((await confirmBatch(resumed, 3, 'FAILED')).message, /源标签已变化/);
    assert.deepEqual(deletes, ['/volumes/unselected?force=0']);
  } finally {
    global.fetch = fetchOriginal;
    await app.close();
    t.after(() => rm(dir, { recursive: true, force: true }));
  }
}
test('SQLite fleet approvals, live deletion guards and digest-verified sync resume after restart', (t) =>
  verify(t));
test(
  'PostgreSQL fleet approvals, live deletion guards and digest-verified sync resume after restart',
  { skip: !postgresTestUrl },
  (t) => withIsolatedPostgres(postgresTestUrl!, (url) => verify(t, url)),
);
