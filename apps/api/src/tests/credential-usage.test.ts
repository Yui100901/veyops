import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { SshService } from '../infrastructure/ssh/ssh.service';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

async function verifyUsage(url?: string) {
  const password = randomBytes(24).toString('hex');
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
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue({
      probe: async (target: { name: string }) => ({
        exitCode: target.name === 'A' ? 0 : 1,
        output: '',
      }),
    })
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const api = request.agent(app.getHttpServer()),
      viewer = request.agent(app.getHttpServer());
    await api.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    const db = app.get(DatabaseService).db;
    const owner = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const dates = { created_at: Date.now(), updated_at: Date.now() };
    await db
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'viewer',
        password_hash: owner.password_hash,
        role: 'VIEWER',
        ...dates,
      })
      .execute();
    await viewer.post('/api/v1/auth/login').send({ username: 'viewer', password }).expect(201);
    const base = '/api/v1/credentials';
    const c = (
      await api
        .post(base)
        .send({ name: 'Shared login', type: 'SSH_PASSWORD', secret: { password } })
        .expect(201)
    ).body.data.id as string;
    const inspect = base + '/' + c + '/usage';
    const a = randomUUID(),
      b = randomUUID(),
      project = randomUUID(),
      graph = randomUUID();
    const saved = await db
      .selectFrom('credentials')
      .selectAll()
      .where('id', '=', c)
      .executeTakeFirstOrThrow();
    await db
      .insertInto('servers')
      .values(
        [a, b].map((id, index) => ({
          id,
          name: index ? 'B' : 'A',
          host: '192.0.2.' + (index + 1),
          username: 'tester',
          credential_id: c,
          automatic_execution_credential_nonce: saved.nonce,
          ...dates,
        })),
      )
      .execute();
    await db
      .insertInto('projects')
      .values({
        id: project,
        slug: 'usage-fixture',
        name: 'Orders',
        created_by: owner.id,
        ...dates,
      })
      .execute();
    function flow(id: string, host?: string) {
      return {
        id,
        name: id,
        nodes: [
          { id: 'start', name: '开始', type: 'START' },
          { id: 'cmd', name: '检查', type: 'CHECK', shell: { serverId: host } },
          { id: 'end', name: '结束', type: 'END' },
        ],
        edges: [
          { from: 'start', to: 'cmd' },
          { from: 'cmd', to: 'end' },
        ],
      };
    }
    const fixed = JSON.stringify({ flows: [flow('deploy', a), flow('unused')] }),
      blank = JSON.stringify({ flows: [flow('deploy'), flow('unused')] });
    await db
      .insertInto('execution_graphs')
      .values({
        id: graph,
        project_id: project,
        revision: 2,
        published_version: 2,
        draft_json: blank,
        ...dates,
      })
      .execute();
    await db
      .insertInto('execution_graph_versions')
      .values(
        [fixed, blank].map((definition_json, i) => ({
          id: randomUUID(),
          graph_id: graph,
          version: i + 1,
          source_revision: i + 1,
          definition_json,
          created_by: owner.id,
          created_at: dates.created_at,
        })),
      )
      .execute();
    const detail = async (history = false) =>
      (await api.get(inspect + '?history=' + history).expect(200)).body.data;
    const data = await detail();
    assert.equal(data.total, 3);
    assert.equal((await api.get(base + '/usage-summary').expect(200)).body.data[c], 3);
    assert.ok(
      data.items.some(
        (r: { href: string; state: string }) =>
          r.href.includes('flow=deploy') && r.state === 'RUNNABLE',
      ),
    );
    assert.equal((await viewer.get(inspect).expect(200)).body.data.total, 2);
    await viewer
      .post(inspect + '/check')
      .send({ kind: 'server', target: a })
      .expect(403);
    assert.equal(
      (
        await api
          .post(inspect + '/check')
          .send({ kind: 'server', target: a })
          .expect(201)
      ).body.data.status,
      'VERIFIED',
    );
    assert.equal(
      (
        await api
          .post(inspect + '/check')
          .send({ kind: 'server', target: b })
          .expect(201)
      ).body.data.status,
      'FAILED',
    );
    const checked = await detail();
    for (const secret of [password, saved.nonce, saved.ciphertext, saved.auth_tag])
      assert.ok(!JSON.stringify(checked).includes(secret));
    assert.equal(Object.keys(checked.checks).length, 2);
    await api
      .patch(base + '/' + c)
      .send({ secret: { password: randomBytes(24).toString('hex') } })
      .expect(200);
    const rotated = await detail();
    assert.deepEqual(rotated.checks, {});
    assert.ok(rotated.items.some((r: { impact: string }) => r.impact.includes('已失效')));
    await api
      .post('/api/v1/projects/' + project + '/execution-graph/versions/1/retire')
      .send({})
      .expect(201);
    assert.equal((await detail()).total, 2);
    await db.updateTable('servers').set({ credential_id: null }).where('id', '=', a).execute();
    assert.equal((await detail()).total, 1);
    const historical = await detail(true);
    assert.equal(historical.total, 1);
    assert.ok(historical.items[0].paths.some((path: string) => path.includes('A')));
    assert.equal((await viewer.get(inspect + '?history=true').expect(200)).body.data.total, 0);
    await api
      .post(inspect + '/check')
      .send({ kind: 'server', target: a })
      .expect(409);
    const task = randomUUID();
    await db
      .insertInto('tasks')
      .values({
        id: task,
        task_type: 'COMMAND',
        name: '已执行任务',
        created_by: owner.id,
        payload_json: '{}',
        status: 'SUCCESS',
        ...dates,
      })
      .execute();
    await db
      .insertInto('task_targets')
      .values({
        id: randomUUID(),
        task_id: task,
        server_id: a,
        server_name_snapshot: 'A-当时名称',
        host_snapshot: '192.0.2.1',
        credential_id_snapshot: c,
        status: 'SUCCESS',
      })
      .execute();
    const recorded = (await detail(true)).items.find(
      (r: { key: string }) => r.key === 'task/' + task,
    );
    assert.deepEqual(recorded.paths, ['A-当时名称']);
    const serviceId = randomUUID();
    await db
      .insertInto('services')
      .values({ id: serviceId, project_id: project, name: 'Orders DB', slug: 'db', ...dates })
      .execute();
    const host = { id: b, name: 'B', credentialId: c };
    await db
      .insertInto('service_protection_configs')
      .values({
        service_id: serviceId,
        project_id: project,
        owner_id: owner.id,
        revision: 1,
        next_at: null,
        cleanup_at: dates.created_at,
        updated_at: dates.updated_at,
        config_json: JSON.stringify({
          source: { target: host },
          storage: { target: host },
          validation: { target: host },
        }),
      })
      .execute();
    const protection = (await detail()).items.find(
      (r: { key: string }) => r.key === 'protection/' + serviceId,
    );
    assert.equal(protection.paths.length, 3);
    assert.ok(protection.href.includes('panel=data-protection'));
    assert.ok(
      !(await viewer.get(inspect)).body.data.items.some(
        (r: { key: string }) => r.key === 'protection/' + serviceId,
      ),
    );
    const hidden = randomUUID();
    await db
      .insertInto('credentials')
      .values({ ...saved, id: hidden, type: 'ENVIRONMENT_VARIABLE' })
      .execute();
    await api.get(base + '/' + hidden + '/usage').expect(404);
    assert.ok(!Object.hasOwn((await api.get(base + '/usage-summary')).body.data, hidden));
  } finally {
    await app.close();
  }
}
test('SQLite credential reverse references preserve retirement evidence and expire checks after rotation', () =>
  verifyUsage());
test(
  'PostgreSQL credential reverse references preserve retirement evidence and expire checks after rotation',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verifyUsage),
);
