import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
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
    const host = randomUUID(),
      peer = randomUUID(),
      project = randomUUID(),
      otherProject = randomUUID(),
      service = randomUUID(),
      otherService = randomUUID(),
      location = randomUUID(),
      monitor = randomUUID(),
      event = randomUUID(),
      member = randomUUID();
    await db
      .insertInto('servers')
      .values([host, peer].map((id) => ({ ...dt, id, name: id, username: 'test', host: 'local' })))
      .execute();
    await db
      .insertInto('projects')
      .values(
        [project, otherProject].map((id) => ({
          ...dt,
          id,
          name: id,
          slug: id,
          created_by: user.id,
        })),
      )
      .execute();
    await db
      .insertInto('services')
      .values(
        [
          [project, service],
          [otherProject, otherService],
        ].map(([project_id, id]) => ({ ...dt, project_id, id, name: 'same', slug: 'same' })),
      )
      .execute();
    await db
      .insertInto('service_monitors')
      .values({
        id: monitor,
        name: 'same',
        revision: 1,
        project_id: project,
        service_id: service,
        runtime_name: null,
      })
      .execute();
    await db
      .insertInto('service_log_sources')
      .values({
        id: location,
        monitor_id: monitor,
        server_id: host,
        project_id: project,
        service_id: service,
        type: 'DOCKER',
        enabled: 0,
        monitor_enabled: 0,
        alerts_enabled: 1,
        removed_at: null,
        selector_json: '{}',
        read_from: time,
        next_at: time,
        lease: null,
        lease_until: 0,
        attempted_at: null,
        succeeded_at: null,
        error: null,
      })
      .execute();
    await db
      .insertInto('service_monitor_events')
      .values({
        id: event,
        location_id: location,
        kind: 'FAILED',
        status: 'FAILED',
        message: 'failed',
        level: 'FAILURE',
        created_at: time,
        instances_json: JSON.stringify([{ id: 'exact-instance', name: 'same' }]),
      })
      .execute();

    const ops = request.agent(app.getHttpServer());
    await db
      .insertInto('users')
      .values({
        ...dt,
        id: member,
        username: 'ops',
        password_hash: user.password_hash,
        role: 'OPERATOR',
      })
      .execute();
    await ops.post('/api/v1/auth/login').send({ username: 'ops', password }).expect(201);
    const path = (id: string) => '/api/v1/service-monitor-events/' + id + '/collaboration';
    const otherLoc = randomUUID(),
      otherEvent = randomUUID();
    const loc = await db
      .selectFrom('service_log_sources')
      .selectAll()
      .where('id', '=', location)
      .executeTakeFirstOrThrow();
    await db
      .insertInto('service_log_sources')
      .values({
        ...loc,
        id: otherLoc,
        selector_json: JSON.stringify({ kind: 'CONTAINER_NAME', name: 'worker' }),
      })
      .execute();
    await db
      .updateTable('service_monitor_events')
      .set({ kind: 'UNREACHABLE', status: 'UNREACHABLE', host_event_id: event })
      .where('id', '=', event)
      .execute();
    await db
      .insertInto('service_monitor_events')
      .values({
        id: otherEvent,
        location_id: otherLoc,
        host_event_id: event,
        kind: 'UNREACHABLE',
        status: 'UNREACHABLE',
        level: 'FAILURE',
        message: 'host',
        created_at: time + 1,
      })
      .execute();
    await db
      .insertInto('service_monitor_host_outages')
      .values({ server_id: host, event_id: event })
      .execute();
    await viewer.post(path(event)).send({ action: 'CLAIM', revision: 0 }).expect(403);
    const race = await Promise.all(
      [admin.post(path(event)), ops.post(path(otherEvent))].map((r) =>
        r.send({ action: 'CLAIM', revision: 0 }),
      ),
    );
    assert.deepEqual(race.map((r) => r.status).sort(), [201, 409]);
    const winner = race[0].status === 201 ? admin : ops,
      loser = winner === admin ? ops : admin;
    const task = randomUUID();
    await db
      .insertInto('tasks')
      .values({ ...dt, id: task, task_type: 'COMMAND', created_by: user.id, payload_json: '{}' })
      .execute();
    const move = {
      action: 'TRANSFER',
      revision: 1,
      owner: winner === admin ? member : user.id,
      note: '检查后端日志',
      taskId: task,
    };
    await winner.post(path(otherEvent)).send(move).expect(201);
    await winner.post(path(event)).send(move).expect(409);
    const inbox = (await loser.get('/api/v1/notifications').expect(200)).body.data.items;
    assert.equal(inbox.filter((i: { stage: string }) => i.stage === 'OPERATIONS').length, 1);
    await loser.patch('/api/v1/notifications/read-all').expect(200);
    assert.equal((await viewer.get(path(event))).body.data.history.length, 2);
    assert.equal((await viewer.get('/api/v1/tasks/' + task + '/incidents')).body.data[0].id, event);
    await loser.post(path(event)).send({ action: 'REVIEW', revision: 2 }).expect(409);
    await db.deleteFrom('service_monitor_host_outages').where('server_id', '=', host).execute();
    await db
      .updateTable('service_monitor_events')
      .set({ host_recovered_at: time + 60000 })
      .where('host_event_id', '=', event)
      .execute();
    const old = (await loser.post(path(event)).send({ action: 'REVIEW', revision: 2 }).expect(201))
      .body.data;
    assert.ok(old.reviewedAt);
    const next = randomUUID();
    await db
      .insertInto('service_monitor_events')
      .values({
        id: next,
        location_id: location,
        host_event_id: next,
        kind: 'UNREACHABLE',
        status: 'UNREACHABLE',
        level: 'FAILURE',
        message: 'again',
        created_at: time + 90000,
      })
      .execute();
    assert.equal((await admin.get(path(next))).body.data.owner, null);
    assert.equal((await admin.get(path(otherEvent))).body.data.reviewedAt, old.reviewedAt);
    // A change from FAILED to STOPPED is still the same local incident. A later
    // RUNNING sample closes that episode, without adopting the next failure.
    async function local(offset: number, kind: 'FAILED' | 'STOPPED' | 'RECOVERED') {
      const id = randomUUID();
      await db
        .insertInto('service_monitor_events')
        .values({
          id,
          location_id: otherLoc,
          kind,
          status: kind === 'RECOVERED' ? 'RUNNING' : kind,
          level: kind === 'RECOVERED' ? 'NORMAL' : 'FAILURE',
          message: kind,
          created_at: time + offset,
        })
        .execute();
      return id;
    }
    const fail = await local(200000, 'FAILED'),
      stopped = await local(220000, 'STOPPED');
    await ops.post(path(stopped)).send({ action: 'CLAIM', revision: 0 }).expect(201);
    assert.equal((await viewer.get(path(fail))).body.data.owner, 'ops');
    const recovered = await local(230000, 'RECOVERED'),
      recurrence = await local(240000, 'FAILED');
    assert.equal((await viewer.get(path(recovered))).body.data.state, '已恢复、待复核');
    assert.equal((await viewer.get(path(recurrence))).body.data.state, '待认领');
  } finally {
    await app.close();
  }
}
test('SQLite shared incident ownership, handoff, read receipts and recurrence', () => verify());
test(
  'PostgreSQL shared incident ownership, handoff, read receipts and recurrence',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
