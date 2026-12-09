import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { ExternalJobs } from '../modules/external-jobs/external-jobs.service';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

async function verify(url?: string) {
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js'),
    { DatabaseService } = await import('../core/database/database.service.js'),
    { configureApp } = await import('../bootstrap.js');
  const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db,
      admin = request.agent(app.getHttpServer()),
      viewer = request.agent(app.getHttpServer());
    const time = Date.now() - 600000,
      dt = { created_at: time, updated_at: time };
    const user = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    await db
      .insertInto('users')
      .values({
        ...dt,
        id: randomUUID(),
        username: 'viewer',
        role: 'VIEWER',
        password_hash: user.password_hash,
      })
      .execute();
    for (const [agent, name] of [
      [viewer, 'viewer'],
      [admin, 'root'],
    ] as const)
      await agent.post('/api/v1/auth/login').send({ username: name, password }).expect(201);
    const project = randomUUID(),
      service = randomUUID();
    await db
      .insertInto('projects')
      .values({ ...dt, id: project, name: 'orders', slug: 'orders', created_by: user.id })
      .execute();
    await db
      .insertInto('services')
      .values({ ...dt, id: service, project_id: project, name: 'web', slug: 'web' })
      .execute();

    const engine = app.get(ExternalJobs),
      worker2 = new ExternalJobs(app.get(DatabaseService));
    const due = Date.parse('2026-11-01T02:00:00+08:00'),
      day = 86400000;
    const conf = {
      name: '报表',
      cron: '0 2 * * *',
      timeZone: 'Asia/Shanghai',
      graceMinutes: 30,
      subscribe: true,
    };
    const view = await admin
      .post('/api/v1/external-jobs/preview')
      .send({ cron: conf.cron, timeZone: conf.timeZone })
      .expect(201);
    assert.equal(view.body.data.length, 3);
    const { id, token } = await engine.create(service, conf, user.id, due - 60000),
      base = '/api/v1/external-jobs/' + id;
    const anonymous = request(app.getHttpServer());
    await viewer
      .post('/api/v1/services/' + service + '/external-jobs')
      .send(conf)
      .expect(403);
    const list = await viewer.get('/api/v1/projects/' + project + '/external-jobs').expect(200);
    assert.equal(list.body.data[0].nextDue, due);
    assert.ok(!JSON.stringify(list.body).includes(token));
    await anonymous
      .post(base + '/report')
      .send({ result: 'SUCCESS' })
      .expect(401);
    await Promise.all([engine.tick(due), worker2.tick(due)]);
    await Promise.all([engine.tick(due + 1800000), worker2.tick(due + 1800000)]);
    async function notes() {
      return db
        .selectFrom('operations_notices')
        .selectAll()
        .where('project_id', '=', project)
        .execute();
    }
    assert.equal((await notes()).length, 1);
    const ok = { result: 'SUCCESS' as const, runId: 'repair-one', plannedAt: due };
    const first = await engine.report(id, token, ok, due + 3600000);
    assert.deepEqual(await engine.report(id, token, ok, due + day + 60000), first);
    assert.equal((await notes()).length, 2);
    const h = await engine.history(id);
    assert.equal(h.cycles[0].abnormal_at, due + 1800000);
    assert.equal(h.cycles[0].recovered_at, due + 3600000);
    assert.equal(h.cycles[0].state, 'RECOVERED');
    const second = due + day;
    const fail = {
      result: 'FAILED' as const,
      runId: 'fail-two',
      plannedAt: second,
      summary: 'nonzero exit',
    };
    await engine.report(id, token, fail, second + 60000);
    await engine.report(id, token, fail, second + 120000);
    await worker2.tick(second + 1800000);
    assert.equal((await notes()).length, 3);
    const unknown = await engine.report(
      id,
      token,
      { result: 'SUCCESS', runId: 'unknown' },
      second + 2400000,
    );
    assert.equal(unknown.plannedAt, null);
    assert.equal((await engine.history(id)).cycles[0].state, 'FAILED');
    await viewer
      .post(base + '/receipts/' + unknown.id + '/assign')
      .send({ plannedAt: second })
      .expect(403);
    await admin
      .post(base + '/receipts/' + unknown.id + '/assign')
      .send({ plannedAt: second })
      .expect(201);
    assert.equal((await notes()).length, 4);
    assert.equal((await engine.history(id)).cycles[0].state, 'RECOVERED');
    await viewer
      .post(base + '/control')
      .send({ action: 'rotate' })
      .expect(403);
    const rotated = (
      await admin
        .post(base + '/control')
        .send({ action: 'rotate' })
        .expect(201)
    ).body.data.token;
    assert.notEqual(rotated, token);
    await anonymous
      .post(base + '/report')
      .set('X-Veyops-Job-Token', token)
      .send(ok)
      .expect(401);
    const other = await engine.create(
      service,
      { ...conf, name: 'other', subscribe: false },
      user.id,
      second + 1,
    );
    await anonymous
      .post('/api/v1/external-jobs/' + other.id + '/report')
      .set('X-Veyops-Job-Token', rotated)
      .send(ok)
      .expect(401);
    await anonymous
      .post(base + '/report')
      .set('X-Veyops-Job-Token', rotated)
      .send(ok)
      .expect(201);
    await admin
      .post(base + '/control')
      .send({ action: 'pause' })
      .expect(201);
    await worker2.tick(second + day * 2);
    assert.equal((await notes()).length, 4);
    await admin
      .post(base + '/control')
      .send({ action: 'revoke' })
      .expect(201);
    await anonymous
      .post(base + '/report')
      .set('X-Veyops-Job-Token', rotated)
      .send(ok)
      .expect(401);
    const inbox = (await admin.get('/api/v1/notifications').expect(200)).body.data;
    assert.equal(inbox.unreadCount, 4);
    await admin.patch('/api/v1/notifications/read-all').expect(200);
    assert.equal((await admin.get('/api/v1/notifications')).body.data.unreadCount, 0);
    const rapid = await engine.create(
      service,
      { ...conf, cron: '* * * * *', graceMinutes: 1, subscribe: false },
      user.id,
      due - 60000,
    );
    const later = due + 90 * 60000;
    const replay = await engine.report(
      rapid.id,
      rapid.token,
      { result: 'SUCCESS', runId: 'after-restart', plannedAt: later },
      later + 120000,
    );
    assert.equal(replay.plannedAt, later);
    const backfilled = (await engine.history(rapid.id)).cycles.find((c) => c.due === later);
    assert.equal(backfilled?.state, 'RECOVERED');
    assert.equal(backfilled?.abnormal_at, later + 60000);
  } finally {
    await app.close();
  }
}
test('SQLite external job deadlines, delayed repair, credentials and concurrent workers', () =>
  verify());
test(
  'PostgreSQL external job deadlines, delayed repair, credentials and concurrent workers',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
