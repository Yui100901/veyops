import 'reflect-metadata';
import assert from 'node:assert/strict';
import { createHmac, randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, before, test } from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import {
  normalizeScheduleTiming,
  upcomingTimes,
} from '../modules/operation-schedules/operation-schedule-time';

test('schedule timing stays on its interval anchor and skips missing and repeated Cron wall times', () => {
  const interval = normalizeScheduleTiming({
    type: 'INTERVAL',
    intervalSeconds: 10,
    timeZone: 'Asia/Shanghai',
  });
  assert.deepEqual(upcomingTimes(interval, 15_000, 33_000, 2), [35_000, 45_000]);
  const spring = normalizeScheduleTiming({
    type: 'CRON',
    cron: '30 2 * * *',
    timeZone: 'America/New_York',
  });
  const springStart = Date.parse('2026-03-08T01:00:00-05:00');
  assert.deepEqual(upcomingTimes(spring, springStart, springStart, 1), [
    Date.parse('2026-03-09T02:30:00-04:00'),
  ]);
  const fall = normalizeScheduleTiming({
    type: 'CRON',
    cron: '30 1 * * *',
    timeZone: 'America/New_York',
  });
  const fallStart = Date.parse('2026-11-01T00:00:00-04:00');
  assert.deepEqual(upcomingTimes(fall, fallStart, fallStart, 2), [
    Date.parse('2026-11-01T01:30:00-04:00'),
    Date.parse('2026-11-02T01:30:00-05:00'),
  ]);
  const afterFirst = Date.parse('2026-11-01T01:45:00-04:00');
  assert.deepEqual(upcomingTimes(fall, fallStart, afterFirst, 1), [
    Date.parse('2026-11-02T01:30:00-05:00'),
  ]);
  assert.throws(
    () => normalizeScheduleTiming({ type: 'CRON', timeZone: 'UTC', cron: '* * * * * *' }),
    /五字段/,
  );
});

const postgresTestUrl = process.env.VEYOPS_TEST_POSTGRES_URL;
let directory: string;
const previousDirectory = process.env.DATA_DIR;
before(async () => {
  directory = await mkdtemp(join(tmpdir(), 'veyops-operation-schedules-'));
  process.env.DATA_DIR = directory;
});
after(async () => {
  if (previousDirectory === undefined) delete process.env.DATA_DIR;
  else process.env.DATA_DIR = previousDirectory;
  await rm(directory, { recursive: true, force: true });
});

async function verifySchedules(databaseUrl?: string) {
  const temporaryPassword = 'schedule-fixture-initial';
  const password = 'schedule-fixture-rotated';
  const configuration = {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    DATABASE_URL: databaseUrl,
    DATABASE_PATH: join(directory, 'test.sqlite'),
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: temporaryPassword,
    COOKIE_SECURE: 'false',
  };
  const previous = Object.fromEntries(
    Object.keys(configuration).map((key) => [key, process.env[key]]),
  );
  for (const [key, value] of Object.entries(configuration)) {
    if (value === undefined) delete process.env[key];
    else process.env[key] = value;
  }
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { OperationSchedulesService } =
    await import('../modules/operation-schedules/operation-schedules.service.js');
  const { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js');
  const moduleRef = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = moduleRef.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const api = request.agent(app.getHttpServer());
    const operator = request.agent(app.getHttpServer());
    const base = '/api/v1';
    const signIn = async (session: typeof api, username: string) => {
      await session
        .post(base + '/auth/login')
        .send({ username, password: temporaryPassword })
        .expect(201);
      await session
        .post(base + '/auth/change-password')
        .send({ currentPassword: temporaryPassword, newPassword: password })
        .expect(200);
      await session
        .post(base + '/auth/login')
        .send({ username, password })
        .expect(201);
    };
    await signIn(api, 'root');
    const create = async (path: string, body: object, session = api) =>
      (
        await session
          .post(base + path)
          .send(body)
          .expect(201)
      ).body.data;
    const user = await create('/users', {
      username: 'schedule-owner',
      password: temporaryPassword,
      role: 'OPERATOR',
    });
    await signIn(operator, 'schedule-owner');
    const credential = await create('/credentials', {
      name: 'fixture',
      type: 'SSH_PASSWORD',
      secret: { password: 'test-only-fixture' },
    });
    const serverA = await create('/servers', {
      name: 'Fixture A',
      tags: ['nightly', 'web'],
      host: 'fixture-a.test',
      username: 'ops',
      credentialId: credential.id,
      hostKeyFingerprint: 'a'.repeat(64),
    });
    const serverB = await create('/servers', {
      name: 'Fixture B',
      tags: ['web'],
      host: 'fixture-b.test',
      username: 'ops',
      credentialId: credential.id,
      hostKeyFingerprint: 'b'.repeat(64),
    });
    const group = await create('/server-groups', {
      name: 'Fixture group',
      serverIds: [serverA.id],
    });
    const versionedPlan = await create('/operation-plans', {
      name: 'Fixture versioned plan',
      steps: [{ name: 'Observe', command: 'printf "$VEYOPS_PARAM_MESSAGE"' }],
      parameters: [{ name: 'MESSAGE', type: 'STRING', required: true }],
    });
    await api
      .patch(base + '/operation-plans/' + versionedPlan.id)
      .send({
        name: 'Updated fixture',
        steps: [{ name: 'Observe', command: 'printf "second version"' }],
      })
      .expect(200);
    const historyOfPlan = (
      await api.get(base + '/operation-plans/' + versionedPlan.id + '/versions').expect(200)
    ).body.data;
    const plan = await create('/operation-plans', {
      name: 'Fixture plan',
      steps: [{ name: 'Observe', command: 'uname -a' }],
    });
    const schedule = app.get(OperationSchedulesService);
    const db = app.get(DatabaseService).db;
    const root = '/operation-schedules';
    const body = {
      name: 'Fixture interval',
      kind: 'OPERATION_PLAN',
      sourceId: versionedPlan.id,
      sourceVersion: 1,
      timing: { type: 'INTERVAL', intervalSeconds: 10, timeZone: 'UTC' },
      target: { serverIds: [], groupIds: [group.id] },
      parameters: { MESSAGE: 'first version' },
      requireConfirmation: false,
      maxParallel: 100,
      failurePolicy: 'STOP',
      timeoutSeconds: 37,
    };
    await api
      .post(base + root + '/preview')
      .send({ ...body, kind: 'COMMAND_TEMPLATE' })
      .expect(400);
    await api
      .post(base + root + '/preview')
      .send({ ...body, maxParallel: 101 })
      .expect(400);
    const save = async (data: object, session = api) => {
      const preview = await create(root + '/preview', data, session);
      return create(
        root,
        { ...data, enabled: true, expectedConfigurationHash: preview.configurationHash },
        session,
      );
    };
    const history = async (id: string) =>
      (await api.get(base + root + '/' + id + '/runs').expect(200)).body.data;
    const disable = async (id: string) => api.post(base + root + '/' + id + '/disable').expect(201);
    const workerPlan = await save({
      ...body,
      name: 'Worker fixture',
      timing: { type: 'INTERVAL', intervalSeconds: 1, timeZone: 'UTC' },
      requireConfirmation: true,
    });
    await delay(Math.max(0, workerPlan.nextRunAt - Date.now() + 10));
    await app.get(TaskWorkerService).tick();
    assert.equal((await history(workerPlan.id))[0].status, 'AWAITING_CONFIRMATION');
    await disable(workerPlan.id);
    const interval = await save(body, operator);
    await Promise.all([schedule.tick(interval.nextRunAt), schedule.tick(interval.nextRunAt)]);
    const [first] = await history(interval.id);
    assert.equal((await history(interval.id)).length, 1);
    assert.equal(first.status, 'PENDING');
    assert.equal(first.ownerName, 'schedule-owner');
    const persisted = await db
      .selectFrom('tasks')
      .selectAll()
      .where('id', '=', first.taskId)
      .executeTakeFirstOrThrow();
    const task = JSON.parse(persisted.payload_json);
    assert.equal(
      persisted.operation_plan_version_id,
      historyOfPlan.find((item: { version: number }) => item.version === 1).id,
    );
    assert.equal(task.targets[0].id, serverA.id);
    assert.match(task.steps[0].command, /first version/);
    assert.equal(task.maxParallel, 100);
    assert.equal(task.timeout, 37);
    assert.equal(persisted.created_by, user.id);
    await schedule.tick(interval.nextRunAt + 10_000);
    assert.equal((await history(interval.id))[0].status, 'SKIPPED');
    await api
      .patch(base + '/server-groups/' + group.id)
      .send({ name: 'Fixture group', serverIds: [serverA.id, serverB.id] })
      .expect(200);
    await schedule.tick(interval.nextRunAt + 20_000);
    const all = (await api.get(base + root).expect(200)).body.data;
    assert.equal(all.find((item: { id: string }) => item.id === interval.id).status, 'PAUSED');
    assert.match((await history(interval.id))[0].reason, /目标/);
    await disable(interval.id);

    const rule = await create('/saved-targets', { name: 'Nightly web', tags: ['nightly', 'web'] });
    const savedBody = { ...body, name: 'Saved scope', target: { savedTargetId: rule.id } };
    const scheduled = await save(savedBody, operator);
    const existingPreviewPath = root + '/' + scheduled.id + '/preview';
    const existingPreview = () => create(existingPreviewPath, savedBody, operator);
    await schedule.tick(scheduled.nextRunAt);
    const [original] = await history(scheduled.id);
    assert.deepEqual(original.targetIds, [serverA.id]);
    const tag = async (
      server: { id: string; name: string; host: string; hostKeyFingerprint: string },
      tags: string[],
    ) =>
      api
        .patch(base + '/servers/' + server.id)
        .send({
          name: server.name,
          host: server.host,
          username: 'ops',
          credentialId: credential.id,
          hostKeyFingerprint: server.hostKeyFingerprint,
          tags,
        })
        .expect(200);
    const oldReview = await existingPreview();
    await tag(serverB, ['nightly', 'web']);
    await tag(serverA, ['web']);
    await operator
      .post(base + root + '/' + scheduled.id + '/enable')
      .send({ expectedConfigurationHash: oldReview.configurationHash })
      .expect(409);
    await Promise.all([
      schedule.tick(scheduled.nextRunAt + 10_000),
      schedule.tick(scheduled.nextRunAt + 10_000),
    ]);
    const attempts = await history(scheduled.id);
    assert.equal(attempts.length, 2);
    assert.deepEqual([attempts[0].status, attempts[0].taskId], ['FAILED', null]);
    const paused = (await operator.get(base + root).expect(200)).body.data.find(
      (s: { id: string }) => s.id === scheduled.id,
    );
    assert.equal(paused.status, 'PAUSED');
    assert.deepEqual(
      JSON.parse(
        (
          await db
            .selectFrom('tasks')
            .select('payload_json')
            .where('id', '=', original.taskId)
            .executeTakeFirstOrThrow()
        ).payload_json,
      ).targets.map((t: { id: string }) => t.id),
      [serverA.id],
    );
    // A different plan can confirm the same reusable rule without changing this schedule's baseline.
    const other = await save({ ...savedBody, name: 'Other schedule' }, operator);
    await disable(other.id);
    const review = await existingPreview();
    assert.deepEqual(review.savedTarget.added, [
      { id: serverB.id, name: serverB.name, host: serverB.host },
    ]);
    assert.deepEqual(review.savedTarget.removed, [
      { id: serverA.id, name: serverA.name, host: serverA.host },
    ]);
    const enabled = await create(
      root + '/' + scheduled.id + '/enable',
      { expectedConfigurationHash: review.configurationHash },
      operator,
    );
    assert.deepEqual(enabled.approvedTargetIds, [serverB.id]);
    assert.deepEqual((await existingPreview()).savedTarget.added, []);
    await tag(serverB, []);
    const empty = await existingPreview();
    assert.deepEqual(empty.targets, []);
    assert.equal(empty.savedTarget.removed[0].id, serverB.id);
    await operator
      .post(base + root + '/' + scheduled.id + '/enable')
      .send({ expectedConfigurationHash: empty.configurationHash })
      .expect(400);
    await disable(scheduled.id);

    const graphPlan = await create('/operation-plans', {
      name: 'Fixture shared execution graph',
      entryStartId: 'scheduled-start',
      canvas: {
        model: 'FLOW_V2',
        nodes: [
          { id: 'scheduled-start', type: 'START', name: 'Scheduled execution' },
          {
            id: 'scheduled-shell',
            type: 'FUNCTION',
            operation: 'SHELL',
            name: 'Observe host',
            shell: { command: 'printf "scheduled"' },
          },
          {
            id: 'scheduled-end',
            type: 'END',
            name: 'Finished',
            finish: { workspaceRetention: 'ALWAYS_CLEAN', artifacts: [] },
          },
        ],
        edges: [
          { from: 'scheduled-start', to: 'scheduled-shell' },
          { from: 'scheduled-shell', to: 'scheduled-end' },
        ],
        endpoints: [{ startId: 'scheduled-start', endId: 'scheduled-end' }],
        templates: [],
      },
    });
    const scheduledGraph = await save(
      {
        ...body,
        name: 'Shared graph approval',
        sourceId: graphPlan.id,
        target: { serverIds: [serverA.id, serverB.id] },
        timing: { type: 'ONCE', runAt: Date.now() + 25_000, timeZone: 'UTC' },
        parameters: {},
        requireConfirmation: true,
      },
      operator,
    );
    const dispatchAt = Date.now();
    await db
      .updateTable('operation_schedules')
      .set({ next_run_at: dispatchAt })
      .where('id', '=', scheduledGraph.id)
      .execute();
    const revision = await db
      .selectFrom('operation_schedules')
      .select('revision')
      .where('id', '=', scheduledGraph.id)
      .executeTakeFirstOrThrow();
    const slot = scheduledGraph.id + '/' + revision.revision + '/' + dispatchAt;
    const url =
      base +
      root +
      '/' +
      scheduledGraph.id +
      '/canvas-slots/' +
      revision.revision +
      '/' +
      dispatchAt;
    const signature = createHmac('sha256', Buffer.from(configuration.ENCRYPTION_KEY, 'hex'))
      .update('veyops/canvas-slot/v1/' + slot)
      .digest('hex');
    const previousModules = process.env.GO_CONTROL_MODULES;
    const previousExecutor = process.env.TASK_EXECUTOR;
    try {
      process.env.TASK_EXECUTOR = 'go';
      process.env.GO_CONTROL_MODULES = 'operation-schedules';
      await api.post(url).set('X-Veyops-Slot', 'invalid').expect(403);
      for (let replay = 0; replay < 2; replay++)
        await api.post(url).set('X-Veyops-Slot', signature).expect(201);
    } finally {
      if (previousModules === undefined) delete process.env.GO_CONTROL_MODULES;
      else process.env.GO_CONTROL_MODULES = previousModules;
      if (previousExecutor === undefined) delete process.env.TASK_EXECUTOR;
      else process.env.TASK_EXECUTOR = previousExecutor;
    }
    assert.equal((await history(scheduledGraph.id)).length, 1);
    const [pendingGraph] = await history(scheduledGraph.id);
    assert.equal(pendingGraph.status, 'AWAITING_CONFIRMATION');
    assert.deepEqual(pendingGraph.graphRuns, []);
    const graphApprovalPath =
      root + '/' + scheduledGraph.id + '/runs/' + pendingGraph.id + '/approve';
    const acceptedGraph = await create(graphApprovalPath, { confirmed: true });
    assert.equal(acceptedGraph.taskId, null);
    assert.equal(acceptedGraph.graphRunIds.length, 2);
    const [graphOccurrence] = await history(scheduledGraph.id);
    assert.equal(graphOccurrence.status, 'QUEUED');
    assert.equal(graphOccurrence.taskId, null);
    assert.deepEqual(
      graphOccurrence.graphRuns.map(({ id }: { id: string }) => id).sort(),
      acceptedGraph.graphRunIds.sort(),
    );
    assert.deepEqual(
      graphOccurrence.graphRuns.map(({ serverId }: { serverId: string }) => serverId).sort(),
      [serverA.id, serverB.id].sort(),
    );
    const [planVersion] = (
      await api.get(base + '/operation-plans/' + graphPlan.id + '/versions').expect(200)
    ).body.data;
    const linkedGraph = await db
      .selectFrom('execution_flow_runs as run')
      .innerJoin('execution_graph_versions as version', (join) =>
        join
          .onRef('version.graph_id', '=', 'run.graph_id')
          .onRef('version.version', '=', 'run.version'),
      )
      .select(['run.created_by', 'run.flow_id', 'version.operation_plan_version_id'])
      .where('run.operation_schedule_run_id', '=', pendingGraph.id)
      .execute();
    assert.deepEqual(
      linkedGraph,
      Array.from({ length: 2 }, () => ({
        created_by: user.id,
        flow_id: 'scheduled-start',
        operation_plan_version_id: planVersion.id,
      })),
    );
    await api
      .post(base + graphApprovalPath)
      .send({ confirmed: true })
      .expect(409);

    const guarded = await save(
      {
        ...body,
        name: 'Approval plan',
        kind: 'OPERATION_PLAN',
        sourceId: plan.id,
        timing: { type: 'ONCE', runAt: Date.now() + 30_000, timeZone: 'UTC' },
        parameters: {},
        target: { serverIds: [serverA.id] },
        requireConfirmation: true,
      },
      operator,
    );
    await schedule.tick(guarded.nextRunAt);
    const [approval] = await history(guarded.id);
    assert.equal(approval.status, 'AWAITING_CONFIRMATION');
    const approvalPath = root + '/' + guarded.id + '/runs/' + approval.id + '/approve';
    const accepted = await create(approvalPath, { confirmed: true });
    assert.equal((await history(guarded.id))[0].taskId, accepted.taskId);
    await api
      .post(base + approvalPath)
      .send({ confirmed: true })
      .expect(409);
    await api.delete(base + root + '/' + guarded.id).expect(200);
    assert.equal((await history(guarded.id)).length, 1);

    const expires = await save({
      ...body,
      name: 'Expired approval',
      target: { serverIds: [serverA.id] },
      timing: { type: 'ONCE', runAt: Date.now() + 35_000, timeZone: 'UTC' },
      requireConfirmation: true,
    });
    await schedule.tick(expires.nextRunAt);
    const [expiring] = await history(expires.id);
    await schedule.tick(expiring.confirmationExpiresAt);
    assert.equal((await history(expires.id))[0].status, 'SKIPPED');
    assert.match((await history(expires.id))[0].reason, /超时/);

    const credentialPlan = await save({
      ...body,
      name: 'Credential approval',
      target: { serverIds: [serverA.id] },
      timing: { type: 'ONCE', runAt: Date.now() + 38_000, timeZone: 'UTC' },
      requireConfirmation: true,
    });
    await schedule.tick(credentialPlan.nextRunAt);
    const [credentialApproval] = await history(credentialPlan.id);
    const credentialPath = base + '/credentials/' + credential.id;
    await api.patch(credentialPath).send({ status: 'DISABLED' }).expect(200);
    await api
      .post(base + root + '/' + credentialPlan.id + '/runs/' + credentialApproval.id + '/approve')
      .send({ confirmed: true })
      .expect(409);
    assert.equal((await history(credentialPlan.id))[0].status, 'FAILED');
    assert.match((await history(credentialPlan.id))[0].reason, /SSH/);
    await api.patch(credentialPath).send({ status: 'ACTIVE' }).expect(200);

    const stale = await save(
      {
        ...body,
        name: 'Stale approval',
        timing: { type: 'ONCE', runAt: Date.now() + 40_000, timeZone: 'UTC' },
        target: { serverIds: [serverA.id] },
        requireConfirmation: true,
      },
      operator,
    );
    await schedule.tick(stale.nextRunAt);
    const [staleApproval] = await history(stale.id);
    await api
      .patch(base + '/users/' + user.id)
      .send({ role: 'VIEWER' })
      .expect(200);
    await api
      .post(base + root + '/' + stale.id + '/runs/' + staleApproval.id + '/approve')
      .send({ confirmed: true })
      .expect(409);
    assert.equal((await history(stale.id))[0].status, 'FAILED');
    assert.match((await history(stale.id))[0].reason, /权限/);

    const late = await save({
      ...body,
      name: 'Missed plan',
      timing: { type: 'ONCE', runAt: Date.now() + 50_000, timeZone: 'UTC' },
    });
    await schedule.tick(late.nextRunAt + 600_000);
    const [missed] = await history(late.id);
    assert.equal(missed.status, 'SKIPPED');
    assert.ok(missed.missedUntil > missed.scheduledAt);
    assert.equal(missed.taskId, null);
  } finally {
    await app.close();
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  }
}

test('SQLite scheduled operations serialize ticks, approvals and scope changes', () =>
  verifySchedules());
test(
  'PostgreSQL scheduled operations serialize ticks, approvals and scope changes',
  { skip: !postgresTestUrl },
  async () => {
    const { withIsolatedPostgres } = await import('./helpers/isolated-postgres.js');
    await withIsolatedPostgres(postgresTestUrl!, verifySchedules);
  },
);
