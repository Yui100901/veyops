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
      plan = randomUUID();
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
    const base = '/api/v1/service-monitor-events/' + event + '/changes';
    async function restart(instance: string, server: string, minutes: number) {
      const id = randomUUID();
      await db
        .insertInto('runtime_operations')
        .values({
          id,
          server_id: server,
          actor_id: user.id,
          type: 'DOCKER',
          instance_id: instance,
          name: 'same',
          action: 'RESTART',
          status: 'SUCCEEDED',
          observed: null,
          observed_at: null,
          created_at: time + minutes * 60000,
        })
        .execute();
      return id;
    }
    const restartId = await restart('exact-instance', host, -3);
    await restart('exact-instance', peer, -1);
    await restart('exact-instance', host, -31);
    const remote = await restart('different', peer, -4);
    await db
      .insertInto('runtime_change_links')
      .values({
        operation_id: remote,
        location_id: randomUUID(),
        project_id: project,
        service_id: service,
      })
      .execute();
    async function task(
      type: string,
      minutes: number | null,
      project_id: string | null = null,
      service_id: string | null = null,
    ) {
      const id = randomUUID();
      await db
        .insertInto('tasks')
        .values({
          ...dt,
          id,
          task_type: type,
          created_by: user.id,
          project_id,
          service_id,
          payload_json: '{"script":"secret detail"}',
        })
        .execute();
      await db
        .insertInto('task_targets')
        .values({
          id: randomUUID(),
          task_id: id,
          server_id: host,
          host_snapshot: 'local',
          server_name_snapshot: 'host',
          status: 'SUCCEEDED',
          started_at: minutes === null ? null : time + minutes * 60000,
        })
        .execute();
      return id;
    }
    const config = await task('CONFIG_FILE', -7),
      preview = randomUUID();
    await db
      .insertInto('config_file_previews')
      .values({
        id: preview,
        owner_id: user.id,
        created_at: time,
        expires_at: time,
        path: '/example',
        sensitive: 1,
        validation: '',
        group_id: null,
        reference_server_id: null,
        source_digest: '',
        encrypted_source: null,
        targets_json: '[]',
        task_id: config,
      })
      .execute();
    await db
      .insertInto('config_file_changes')
      .values({
        id: randomUUID(),
        task_id: config,
        preview_id: preview,
        server_id: host,
        restore_of: null,
        result: 'SUCCEEDED',
        restore_task_id: null,
      })
      .execute();
    await task('COMMAND', null, project, service);
    const other = await task('COMMAND', -5, otherProject, otherService),
      response = await task('OPERATION_PLAN', 3);
    await db
      .insertInto('operation_plans')
      .values({ ...dt, id: plan, name: 'response', created_by: user.id })
      .execute();
    await db
      .insertInto('service_monitor_responses')
      .values({
        id: randomUUID(),
        event_id: event,
        task_id: response,
        plan_id: plan,
        run_id: null,
        created_at: time,
      })
      .execute();
    async function audit(
      action: string,
      resource_type: string,
      resource_id: string,
      details: object,
    ) {
      await db
        .insertInto('audit_logs')
        .values({
          id: randomUUID(),
          actor_type: 'USER',
          user_id: user.id,
          action,
          resource_type,
          resource_id,
          details_json: JSON.stringify({ ...details, script: 'secret detail' }),
          created_at: time,
        })
        .execute();
    }
    await audit('runtime_service.request', 'server', host, { operationId: restartId });
    await audit('operation_plan.run', 'task', response, {});
    await audit('config-file.result', 'task', config, { serverId: host });
    await audit('config-file.result', 'task', config, { serverId: peer });
    type Item = {
      key: string;
      kind: string;
      relation: string;
      at: number;
      href: string;
      origin: string;
      evidence: unknown[];
    };
    const read = async (agent: typeof admin, path: string) => {
      const res = await agent.get(path).expect(200);
      return res.body.data as { items: Item[]; nextCursor: string | null };
    };
    const direct = await read(admin, base);
    assert.deepEqual(
      direct.items.map((r) => [r.kind, r.relation]),
      [
        ['OPERATION_PLAN', 'RESPONSE'],
        ['RESTART', 'INSTANCE'],
        ['RESTART', 'SERVICE'],
      ],
    );
    assert.deepEqual(
      direct.items.map((r) => r.evidence.length),
      [1, 1, 0],
    );
    assert.ok(!JSON.stringify(direct).includes('secret detail'));
    assert.ok(direct.items[1].href.includes(restartId));
    const all = await read(admin, base + '?scope=host');
    assert.equal(all.items.length, 5);
    assert.equal(all.items.find((r) => r.href.endsWith(other))?.relation, 'HOST');
    assert.equal(all.items.find((r) => r.kind === 'CONFIG_APPLY')?.evidence.length, 1);
    await viewer.get(base + '?scope=host').expect(403);
    assert.ok((await read(viewer, base)).items.every((r) => !r.evidence.length));
    await admin.get(base + '?cursor=bad').expect(400);
    const pipeline = randomUUID(),
      version = randomUUID(),
      env = randomUUID();
    await db
      .insertInto('environments')
      .values({ ...dt, id: env, project_id: project, name: 'stage', slug: 'stage' })
      .execute();
    await db
      .insertInto('pipelines')
      .values({ ...dt, id: pipeline, name: 'publish', project_id: project, service_id: service })
      .execute();
    await db
      .insertInto('pipeline_versions')
      .values({
        id: version,
        pipeline_id: pipeline,
        version: 1,
        definition_json: '{}',
        created_at: time,
        created_by: user.id,
      })
      .execute();
    const release = randomUUID();
    for (const rollback of [false, true]) {
      const taskId = await task('PIPELINE', -8, project, service),
        run = randomUUID();
      const target = await db
        .selectFrom('task_targets')
        .select('id')
        .where('task_id', '=', taskId)
        .executeTakeFirstOrThrow();
      await db
        .insertInto('pipeline_runs')
        .values({
          id: run,
          task_id: taskId,
          pipeline_id: pipeline,
          pipeline_version_id: version,
          project_id: project,
          service_id: service,
          environment_id: env,
          git_ref: 'main',
          commit_sha: 'ref',
          build_location_snapshot: 'server',
          artifact_type_snapshot: 'directory',
          trigger_type: rollback ? 'MANUAL' : 'WEBHOOK',
          created_at: time,
        })
        .execute();
      await db
        .insertInto('deployment_records')
        .values({
          id: rollback ? randomUUID() : release,
          pipeline_run_id: run,
          task_target_id: target.id,
          service_id: service,
          environment_id: env,
          server_id: host,
          status: 'SUCCESS',
          started_at: time - 480000,
          finished_at: time - (rollback ? 360000 : 420000),
          rollback_of_deployment_id: rollback ? release : null,
        })
        .execute();
      await audit(rollback ? 'deployment.rollback' : 'pipeline.run', 'task', taskId, {});
    }
    const changes = (await read(admin, base)).items.filter(
      (r) => r.kind === 'DEPLOY' || r.kind === 'ROLLBACK',
    );
    assert.deepEqual(
      changes.map((r) => [r.kind, r.origin, r.relation, r.at, r.evidence.length]),
      [
        ['ROLLBACK', 'MANUAL', 'SERVICE', time - 360000, 1],
        ['DEPLOY', 'WEBHOOK', 'SERVICE', time - 420000, 1],
      ],
    );
    for (let i = 0; i < 26; i++) await restart('exact-instance', host, -2);
    const page = await read(admin, base);
    assert.equal(page.items.length, 25);
    assert.ok(page.nextCursor);
    const second = await read(admin, base + '?cursor=' + page.nextCursor);
    assert.equal(second.nextCursor, null);
    assert.equal(new Set([...page.items, ...second.items].map((r) => r.key)).size, 31);
    assert.deepEqual((await read(admin, base)).items, page.items);
  } finally {
    await app.close();
  }
}
test('SQLite event change scope, time, audit correlation and cursor pagination', () => verify());
test(
  'PostgreSQL event change scope, time, audit correlation and cursor pagination',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
