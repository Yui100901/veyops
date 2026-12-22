import 'reflect-metadata';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { randomBytes, randomUUID } from 'node:crypto';
import { test, type TestContext } from 'node:test';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { testGateway } from './helpers/graph-gateway';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';
import { activeMaintenance } from '../modules/service-logs/maintenance-windows';

async function checkWindows(t: TestContext, url?: string) {
  const binary = process.env.VEYOPS_TEST_MAINTENANCE_GATEWAY;
  const dir = binary && !url ? await mkdtemp(join(tmpdir(), 'veyops-impact-')) : undefined;
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: dir ? join(dir, 'test.db') : ':memory:',
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: 'window-fixture-password',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db;
    const base = '/api/v1/maintenance-windows';
    // The Go preview checks membership in the authoritative node registry.
    if (binary) execFileSync(binary, ['migrate']);
    const gateway = await testGateway(t, app, 'maintenance-windows', binary);
    const operator = request.agent(gateway);
    const viewer = request.agent(gateway);
    const owner = await db
      .selectFrom('users')
      .select('password_hash')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const now = Date.now();
    const time = { created_at: now, updated_at: now };
    for (const role of ['VIEWER', 'OPERATOR'] as const) {
      await db
        .insertInto('users')
        .values({ id: randomUUID(), username: role, role, ...owner, ...time })
        .execute();
      await (role === 'VIEWER' ? viewer : operator)
        .post('/api/v1/auth/login')
        .send({ username: role, password: process.env.ADMIN_PASSWORD })
        .expect(201);
    }
    const one = randomUUID(),
      two = randomUUID(),
      group = randomUUID(),
      monitor = randomUUID(),
      location = randomUUID();
    await db
      .insertInto('servers')
      .values(
        [one, two].map((id) => ({ id, name: id, host: '127.0.0.1', username: 'test', ...time })),
      )
      .execute();
    await db
      .insertInto('server_groups')
      .values({ id: group, name: 'batch', created_at: now })
      .execute();
    await db
      .insertInto('server_group_members')
      .values({ group_id: group, server_id: one, created_at: now })
      .execute();
    await db
      .insertInto('service_monitors')
      .values({
        id: monitor,
        name: 'web',
        project_id: null,
        service_id: null,
        runtime_name: null,
        revision: 1,
      })
      .execute();
    await db
      .insertInto('service_log_sources')
      .values({
        id: location,
        monitor_id: monitor,
        server_id: one,
        project_id: null,
        service_id: null,
        type: 'SYSTEMD',
        enabled: 0,
        monitor_enabled: 1,
        alerts_enabled: 1,
        removed_at: null,
        selector_json: '{}',
        read_from: now,
        next_at: now,
        lease: null,
        lease_until: 0,
        attempted_at: null,
        succeeded_at: null,
        error: null,
      })
      .execute();
    const peer = randomUUID();
    const stored = await db
      .selectFrom('service_log_sources')
      .selectAll()
      .where('id', '=', location)
      .executeTakeFirstOrThrow();
    await db
      .insertInto('service_log_sources')
      .values({ ...stored, id: peer, server_id: two, monitor_enabled: 0 })
      .execute();
    await db
      .insertInto('service_monitor_observations')
      .values(
        [location, peer].map((id, i) => ({
          location_id: id,
          status: 'RUNNING',
          checked_at: now - (i ? 120000 : 0),
          message: '',
          instances_json: '[]',
          config_key: '',
          next_at: now,
          lease: null,
          lease_until: 0,
        })),
      )
      .execute();
    const user = (
      await db
        .selectFrom('users')
        .select('id')
        .where('username', '=', 'root')
        .executeTakeFirstOrThrow()
    ).id;
    const task = randomUUID();
    await db
      .insertInto('tasks')
      .values({
        id: task,
        task_type: 'COMMAND',
        status: 'PENDING',
        name: 'wait',
        payload_json: '{}',
        created_by: user,
        ...time,
      })
      .execute();
    await db
      .insertInto('task_targets')
      .values({
        id: randomUUID(),
        task_id: task,
        server_id: one,
        host_snapshot: 'host',
        server_name_snapshot: 'first',
      })
      .execute();
    const project = randomUUID(),
      service = randomUUID();
    await db
      .insertInto('projects')
      .values({ id: project, name: 'orders', slug: 'orders', created_by: user, ...time })
      .execute();
    await db
      .insertInto('services')
      .values({ id: service, project_id: project, name: 'db', slug: 'db', ...time })
      .execute();
    const endpoint = (id: string) => ({ target: { id } });
    await db
      .insertInto('service_protection_configs')
      .values({
        service_id: service,
        project_id: project,
        owner_id: user,
        config_json: JSON.stringify({
          source: endpoint(two),
          storage: endpoint(one),
          validation: null,
          cron: '* * * * *',
          timeZone: 'UTC',
        }),
        revision: 1,
        next_at: now + 10000,
        cleanup_at: now,
        updated_at: now,
      })
      .execute();
    await db
      .insertInto('operation_schedules')
      .values(
        ['ENABLED', 'DISABLED'].map((status) => ({
          id: randomUUID(),
          name: 'schedule-' + status,
          owner_id: user,
          kind: 'COMMAND_TEMPLATE',
          source_id: randomUUID(),
          source_version: 1,
          config_json: JSON.stringify({
            anchorAt: now - 120000,
            timing: { type: 'CRON', cron: '* * * * *', timeZone: 'UTC' },
          }),
          approved_targets_json: JSON.stringify({ ids: [one] }),
          status,
          next_run_at: now - 60000,
          ...time,
        })),
      )
      .execute();
    const graphId = randomUUID();
    const definition = JSON.stringify({
      flows: [
        {
          id: 'deploy',
          name: '部署',
          edges: [
            { from: 'deploy', to: 'check' },
            { from: 'check', to: 'end' },
          ],
          nodes: [
            { id: 'deploy', name: '部署', type: 'START' },
            { id: 'check', name: '检查', type: 'CHECK', shell: { serverId: one } },
            { id: 'end', name: '结束', type: 'END' },
          ],
        },
      ],
    });
    await db
      .insertInto('execution_graphs')
      .values({
        id: graphId,
        project_id: project,
        revision: 1,
        published_version: 1,
        draft_json: definition,
        ...time,
      })
      .execute();
    await db
      .insertInto('execution_graph_versions')
      .values({
        id: randomUUID(),
        graph_id: graphId,
        version: 1,
        source_revision: 1,
        definition_json: definition,
        created_by: user,
        created_at: now,
      })
      .execute();
    await db
      .insertInto('execution_graph_triggers')
      .values(
        ['CRON', 'WEBHOOK'].map((kind) => ({
          id: randomUUID(),
          name: kind,
          kind,
          project_id: project,
          flow_id: 'deploy',
          version: 1,
          enabled: 1,
          next_at: kind === 'CRON' ? now + 30000 : null,
          created_by: user,
          config_json: JSON.stringify(
            kind === 'CRON' ? { cron: '* * * * *', timeZone: 'UTC' } : {},
          ),
          ...time,
        })),
      )
      .execute();
    const scope = { serverIds: [one], startsAt: now, endsAt: now + 3600000 };
    await viewer
      .post(base + '/impact')
      .send(scope)
      .expect(403);
    await operator
      .post(base + '/impact')
      .send({ ...scope, serverIds: [randomUUID()] })
      .expect(400);
    const impact = (
      await operator
        .post(base + '/impact')
        .send(scope)
        .expect(201)
    ).body.data;
    const rules = impact.evidence.filter((r: { source: string }) => r.source === '执行流触发器');
    assert.equal(rules.length, 2);
    assert.equal(rules.find((r: { name: string }) => r.name.endsWith('CRON')).at, now + 30000);
    assert.equal(rules.find((r: { name: string }) => r.name.endsWith('WEBHOOK')).at, undefined);
    const scheduledJobs = impact.evidence.filter(
      (r: { source: string }) => r.source === '定时作业',
    );
    assert.deepEqual(
      scheduledJobs.map((r: { name: string }) => r.name),
      ['schedule-ENABLED'],
    );
    assert.ok(scheduledJobs[0].at >= scope.startsAt && scheduledJobs[0].at < scope.endsAt);
    assert.equal(impact.services[0].positions.length, 2);
    assert.deepEqual(
      impact.services[0].positions
        .map((r: { affected: boolean; health: string }) => [r.affected, r.health])
        .sort(),
      [
        [false, '未知'],
        [true, '健康'],
      ],
    );
    assert.ok(impact.evidence.some((r: { href: string }) => r.href === '#/tasks/' + task));
    assert.ok(
      impact.evidence.some(
        (r: { detail: string; at: number }) =>
          r.detail.includes('备份存储机') && r.at === now + 10000,
      ),
    );
    assert.equal((await db.selectFrom('maintenance_windows').select('id').execute()).length, 0);
    const target = { scopeType: 'GROUP', scopeId: group };
    const fields = { reason: 'scheduled upgrade', startsAt: now - 5000, endsAt: now + 3600000 };
    await request(app.getHttpServer()).get(base).expect(401);
    await viewer.get(base).expect(403);
    await viewer
      .post(base + '/preview')
      .send(target)
      .expect(403);
    const preview = async (scope: typeof target) =>
      (
        await operator
          .post(base + '/preview')
          .send(scope)
          .expect(201)
      ).body.data;
    const before = await preview(target);
    assert.deepEqual(before.servers, [{ id: one, name: one }]);
    assert.deepEqual(before.locations, [
      { id: location, monitorId: monitor, monitorName: 'web', serverId: one, type: 'SYSTEMD' },
    ]);
    await db
      .insertInto('server_group_members')
      .values({ group_id: group, server_id: two, created_at: now })
      .execute();
    const create = { ...target, ...fields, revision: before.revision };
    await operator.post(base).send(create).expect(409);
    assert.equal((await db.selectFrom('maintenance_windows').select('id').execute()).length, 0);
    const after = await preview(target);
    const input = { ...create, revision: after.revision };
    await viewer.post(base).send(input).expect(403);
    await operator
      .post(base)
      .send({ ...input, reason: ' ' })
      .expect(400);
    await operator
      .post(base)
      .send({ ...input, endsAt: 0 })
      .expect(400);
    const active = (await operator.post(base).send(input).expect(201)).body.data;
    assert.equal(active.state, 'ACTIVE');
    assert.equal(active.servers.length, 2);
    await db.deleteFrom('server_group_members').where('group_id', '=', group).execute();
    assert.equal(await activeMaintenance(db, two, now), true);
    const single = { scopeType: 'SERVER', scopeId: two };
    const snapshot = await preview(single);
    const overlap = (
      await operator
        .post(base)
        .send({ ...single, ...fields, revision: snapshot.revision })
        .expect(201)
    ).body.data;
    assert.equal(await activeMaintenance(db, one, fields.startsAt - 1), false);
    assert.equal(await activeMaintenance(db, one, fields.startsAt), true);
    assert.equal(await activeMaintenance(db, one, fields.endsAt), false);
    await viewer.post(base + '/' + active.id + '/end').expect(403);
    const end = async (id: string) =>
      (await operator.post(base + '/' + id + '/end').expect(201)).body.data.endedAt;
    const endedAt = await end(active.id);
    assert.equal(await end(active.id), endedAt);
    assert.equal(await activeMaintenance(db, one, endedAt), false);
    assert.equal(await activeMaintenance(db, two, endedAt), true);
    await end(overlap.id);
    assert.equal(await activeMaintenance(db, two, Date.now()), false);
    const scheduled = (
      await operator
        .post(base)
        .send({ ...single, ...fields, startsAt: now + 60_000, revision: snapshot.revision })
        .expect(201)
    ).body.data;
    assert.equal(scheduled.state, 'SCHEDULED');
    assert.equal(await activeMaintenance(db, two, Date.now()), false);
    await end(scheduled.id);
    assert.equal(await activeMaintenance(db, two, scheduled.startsAt), false);
    const list = (await operator.get(base).expect(200)).body.data;
    assert.equal(list.length, 3);
    assert.equal(list.find((w: { id: string }) => w.id === active.id).servers.length, 2);
    assert.equal(
      (
        await db
          .selectFrom('audit_logs')
          .select('id')
          .where('action', '=', 'maintenance_window.end')
          .execute()
      ).length,
      3,
    );
    await operator
      .post(base + '/preview')
      .send({ scopeType: 'SERVER', scopeId: randomUUID() })
      .expect(404);
  } finally {
    if (dir) t.after(() => rm(dir, { recursive: true, force: true }));
    await app.close();
  }
}
test('SQLite maintenance API authorizes operators, freezes previewed hosts and respects overlapping windows', (t) =>
  checkWindows(t));
test(
  'PostgreSQL maintenance API authorizes operators, freezes previewed hosts and respects overlapping windows',
  { skip: !postgresTestUrl },
  (t) => withIsolatedPostgres(postgresTestUrl!, (url) => checkWindows(t, url)),
);
