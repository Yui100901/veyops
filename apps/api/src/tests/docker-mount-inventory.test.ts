import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID, randomBytes } from 'node:crypto';

import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { SshService, type SshOptions } from '../infrastructure/ssh/ssh.service';
import { collectMounts } from '../modules/service-logs/mount-inventory-collector';
import { parseMountInventory } from '../modules/service-logs/mount-inventory-data';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

const fixture = {
  engine: 'local-engine',
  notes: ['CONTAINER_INSPECT'],
  containers: [
    {
      id: 'a'.repeat(64),
      name: 'stopped-app',
      state: 'exited',
      runtimeLabel: null,
      composeProject: null,
      composeService: null,
      hints: 'shared',
      mounts: null,
    },
  ],
  volumes: [],
};
test('Engine mount inventory includes stopped containers and unattached volumes', async () => {
  const sample = await collectMounts({
    json: async (path: string) =>
      path === '/info'
        ? { ID: 'fixture' }
        : path === '/volumes'
          ? {
              Volumes: [
                { Name: 'unused', Driver: 'local', Scope: 'local', Mountpoint: '/vol/unused' },
              ],
            }
          : [
              {
                Id: 'a'.repeat(64),
                Names: ['/stopped'],
                State: 'exited',
                Mounts: [{ Type: 'bind', Source: '/old', Destination: '/new', RW: false }],
              },
            ],
  } as never);
  assert.equal(sample.volumes[0]?.name, 'unused');
  assert.deepEqual(sample.containers[0]?.mounts?.[0], {
    type: 'bind',
    name: null,
    source: '/old',
    target: '/new',
    rw: false,
  });
});
async function verify(url?: string) {
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  let calls = 0,
    offline = false;
  let release!: () => void, started!: () => void;
  const gate = new Promise<void>((r) => (release = r)),
    entered = new Promise<void>((r) => (started = r));
  const m = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue({
      withDocker: async () => {
        calls++;
        started();
        await gate;
        if (offline) throw new Error('private error detail');
        return parseMountInventory(JSON.stringify(fixture));
      },
    })
    .compile();
  const app = m.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db,
      agent = request.agent(app.getHttpServer()),
      viewer = request.agent(app.getHttpServer());
    await agent.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    const owner = await db
      .selectFrom('users')
      .select('password_hash')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const at = { created_at: Date.now(), updated_at: Date.now() };
    await db
      .insertInto('users')
      .values({ ...owner, id: randomUUID(), username: 'viewer', role: 'VIEWER', ...at })
      .execute();
    await viewer.post('/api/v1/auth/login').send({ username: 'viewer', password }).expect(201);
    const id = randomUUID(),
      other = randomUUID();
    await db
      .insertInto('servers')
      .values(
        [id, other].map((id) => ({ id, name: 'Linux', host: 'test', username: 'ops', ...at })),
      )
      .execute();
    await db.updateTable('monitor_settings').set({ enabled: 1 }).execute();
    const path = '/api/v1/servers/' + id + '/docker-mount-reports';
    await viewer.post(path).send({}).expect(403);
    assert.equal((await agent.get(path)).body.data.length, 0);
    const pending = agent
      .post(path)
      .send({})
      .expect(201)
      .then((r) => r.body.data);
    await entered;
    try {
      await agent.post(path).send({}).expect(409);
    } finally {
      release();
    }
    const first = await pending;
    assert.equal(first.status, 'PARTIAL');
    assert.equal(
      (await viewer.get(path + '/' + first.id).expect(200)).body.data.report.containers[0].hints,
      'shared',
    );
    await viewer.get(path.replace(id, other) + '/' + first.id).expect(404);
    await viewer.get(path).expect(200);
    assert.equal(calls, 1);
    offline = true;
    const failed = (await agent.post(path).send({}).expect(201)).body.data;
    assert.equal(failed.status, 'FAILED');
    assert.equal(failed.report, null);
    assert.ok(!JSON.stringify(failed).includes('private'));
    assert.equal((await viewer.get(path + '/' + first.id)).body.data.report.engine, fixture.engine);
    for (let i = 0; i < 8; i++) await agent.post(path).send({}).expect(201);
    assert.equal((await viewer.get(path)).body.data.length, 8);
    await viewer.get(path + '/' + first.id).expect(404);
  } finally {
    release();
    await app.close();
  }
}
test('SQLite mount report isolation, role checks, partial reports and retention', () => verify());
test(
  'PostgreSQL mount report isolation, role checks, partial reports and retention',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
