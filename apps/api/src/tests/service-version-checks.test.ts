import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as pause } from 'node:timers/promises';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { VersionChecksService } from '../modules/deployments/version-checks.service';
import type { SshTarget } from '../infrastructure/ssh/ssh.service';
import { flowTarget } from './helpers/flow-target';
import { checkStandaloneVersion } from './helpers/standalone-version-fixture';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

type Report = Awaited<ReturnType<VersionChecksService['create']>>;

async function verify(databaseUrl?: string) {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-version-check-'));
  const password = randomBytes(20).toString('hex'),
    initial = randomBytes(20).toString('hex');
  const env = {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    DATABASE_URL: databaseUrl,
    DATABASE_PATH: join(directory, 'db'),
    DATA_DIR: directory,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: initial,
  };
  const previous = Object.keys(env).map((k) => [k, process.env[k]] as const);
  for (const [k, v] of Object.entries(env)) {
    if (v === undefined) delete process.env[k];
    else process.env[k] = v;
  }
  let app: NestExpressApplication | undefined;
  try {
    const { AppModule } = await import('../app.module.js');
    const { configureApp } = await import('../bootstrap.js');
    const { DatabaseService } = await import('../core/database/database.service.js');
    const { SshService } = await import('../infrastructure/ssh/ssh.service.js');
    const runningVersions = new Map<string, string>();
    const offline = new Set<string>();
    const reads: string[] = [];
    const sshFixture: { duringRead?: () => Promise<void> } = {};
    let active = 0,
      peak = 0;
    const module = await Test.createTestingModule({ imports: [AppModule] })
      .overrideProvider(SshService)
      .useValue({
        async execute(target: SshTarget) {
          assert.ok(target.credentialNonce);
          reads.push(target.id);
          active++;
          peak = Math.max(peak, active);
          await sshFixture.duringRead?.();
          await pause(8);
          active--;
          if (offline.has(target.id)) throw Error('unreachable test server');
          return {
            exitCode: 0,
            stdout: 'VEYOPS_VERSION_FILE=' + runningVersions.get(target.id) + '\n',
          };
        },
      })
      .compile();
    app = module.createNestApplication<NestExpressApplication>({ logger: false });
    configureApp(app);
    await app.init();
    const db = app.get(DatabaseService).db;
    const api = request.agent(app.getHttpServer()),
      viewer = request.agent(app.getHttpServer());
    const prefix = '/api/v1';
    await api
      .post(prefix + '/auth/login')
      .send({ username: 'root', password: initial })
      .expect(201);
    await api
      .post(prefix + '/auth/change-password')
      .send({ currentPassword: initial, newPassword: password })
      .expect(200);
    await api
      .post(prefix + '/auth/login')
      .send({ username: 'root', password })
      .expect(201);
    const actor = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const now = Date.now(),
      dates = { created_at: now, updated_at: now };
    await db
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'reader',
        role: 'VIEWER',
        password_hash: actor.password_hash,
        ...dates,
      })
      .execute();
    await viewer
      .post(prefix + '/auth/login')
      .send({ username: 'reader', password })
      .expect(201);
    const projectId = randomUUID(),
      otherProject = randomUUID(),
      serviceId = randomUUID(),
      otherService = randomUUID(),
      environmentId = randomUUID(),
      otherEnvironment = randomUUID(),
      foreignEnvironment = randomUUID();
    const servers = await Promise.all(
      Array.from({ length: 7 }, (_, i) => flowTarget(api, false, '10.0.2.' + (i + 1))),
    );
    await db
      .insertInto('projects')
      .values(
        [projectId, otherProject].map((id, i) => ({
          id,
          name: 'Project ' + i,
          slug: 'version-check-' + i,
          created_by: actor.id,
          ...dates,
        })),
      )
      .execute();
    await db
      .insertInto('services')
      .values(
        [serviceId, otherService].map((id, i) => ({
          id,
          project_id: projectId,
          name: 'svc' + i,
          slug: 'svc' + i,
          ...dates,
        })),
      )
      .execute();
    const selection = {
      serverIds: servers.slice(0, 6),
      groupIds: [],
      strategy: 'PARALLEL',
      maxParallel: 5,
      failurePolicy: 'CONTINUE',
    };
    await db
      .insertInto('environments')
      .values(
        [environmentId, otherEnvironment, foreignEnvironment].map((id, i) => ({
          id,
          name: 'Env ' + i,
          slug: 'env-' + i,
          project_id: i === 2 ? otherProject : projectId,
          default_target_selection_json: i === 0 ? JSON.stringify(selection) : null,
          ...dates,
        })),
      )
      .execute();
    const pipelineId = randomUUID(),
      pipelineVersion = randomUUID(),
      targetId = randomUUID();
    await db
      .insertInto('deployment_targets')
      .values({ id: targetId, name: 'fixture', ...dates })
      .execute();
    await db
      .insertInto('pipelines')
      .values({
        id: pipelineId,
        service_id: serviceId,
        project_id: projectId,
        name: 'pipeline',
        ...dates,
      })
      .execute();
    await db
      .insertInto('pipeline_versions')
      .values({
        id: pipelineVersion,
        pipeline_id: pipelineId,
        version: 1,
        definition_json: '{}',
        created_by: actor.id,
        created_at: now,
      })
      .execute();
    const fixtureRelease = async (
      serverId: string,
      environment: string,
      version: string,
      time: number,
      deployPath = '/srv/version-check-service',
    ) => {
      const task = randomUUID(),
        run = randomUUID(),
        target = randomUUID(),
        id = randomUUID();
      const scopeKey = JSON.stringify([projectId, serviceId, serverId, 'FILE', deployPath]);
      await db
        .insertInto('tasks')
        .values({
          id: task,
          task_type: 'PIPELINE',
          created_by: actor.id,
          project_id: projectId,
          service_id: serviceId,
          environment_id: environment,
          target_id: targetId,
          status: 'SUCCESS',
          payload_json: '{}',
          updated_at: time,
          created_at: time,
        })
        .execute();
      await db
        .insertInto('task_targets')
        .values({
          id: target,
          task_id: task,
          server_id: serverId,
          status: 'SUCCESS',
          release_scope_key: scopeKey,
          started_at: time,
          finished_at: time + 1,
          server_name_snapshot: 'fixture',
          host_snapshot: 'fixture',
        })
        .execute();
      await db
        .insertInto('pipeline_runs')
        .values({
          id: run,
          task_id: task,
          pipeline_id: pipelineId,
          pipeline_version_id: pipelineVersion,
          project_id: projectId,
          service_id: serviceId,
          environment_id: environment,
          target_id: targetId,
          git_ref: 'main',
          commit_sha: 'a'.repeat(40),
          build_location_snapshot: 'TARGET',
          artifact_type_snapshot: 'FILE',
          created_at: time,
        })
        .execute();
      await db
        .insertInto('deployment_records')
        .values({
          id,
          pipeline_run_id: run,
          task_target_id: target,
          service_id: serviceId,
          environment_id: environment,
          server_id: serverId,
          status: 'SUCCESS',
          release_scope_key: scopeKey,
          started_at: time,
          activated_at: time,
          release_version: version,
          deploy_path: deployPath,
          release_snapshot_json: JSON.stringify({
            projectId,
            serviceId,
            environmentId: environment,
            releaseKey: version,
            definition: { artifactType: 'FILE', deployPath },
          }),
        })
        .execute();
      return id;
    };
    const expected = servers.map(() => randomUUID());
    const releases: string[] = [];
    for (const [i, server] of servers.slice(0, 5).entries()) {
      releases.push(await fixtureRelease(server, environmentId, expected[i]!, now));
      runningVersions.set(server, expected[i]!);
    }
    // Same physical location in another environment has a later activation. It cannot override this report's expected version.
    await fixtureRelease(servers[0]!, otherEnvironment, randomUUID(), now + 100);
    const path = prefix + '/projects/' + projectId + '/services/' + serviceId + '/version-checks';
    const options = (await viewer.get(path).query({ environmentId }).expect(200)).body.data;
    assert.equal(options.targets.length, 6);
    assert.equal(options.latest, null);
    assert.equal(reads.length, 0);
    await viewer.post(path).send({ environmentId }).expect(403);
    await api
      .post(path)
      .send({ environmentId, serverIds: [servers[6]] })
      .expect(400);
    await api.post(path).send({ environmentId, serverIds: [] }).expect(400);
    await api.post(path).send({ environmentId, serverIds: null }).expect(400);
    await api.post(path).send({ environmentId: foreignEnvironment }).expect(404);
    await viewer.get(path.replace(projectId, otherProject)).expect(404);
    const run = async (serverIds?: string[]): Promise<Report> =>
      (await api.post(path).send({ environmentId, serverIds }).expect(201)).body.data;
    const first = await run();
    assert.deepEqual(first.counts, { MATCH: 5, DRIFT: 0, UNKNOWN: 0, NO_EXPECTED: 1 });
    assert.ok(peak >= 2);
    assert.equal(reads.length, 5);
    const location = (r: Report, i: number) =>
      r.targets.find((t) => t.serverId === servers[i])!.locations[0]!;
    assert.equal(location(first, 0).expectedRecordId, releases[0]);
    assert.equal(location(first, 0).actual, 'releases/' + expected[0]);
    assert.equal(location(first, 1).actual, 'releases/' + expected[1]);
    runningVersions.set(servers[3]!, randomUUID());
    offline.add(servers[4]!);
    const next = await run(servers.slice(0, 5));
    assert.deepEqual(next.counts, { MATCH: 3, DRIFT: 1, UNKNOWN: 1, NO_EXPECTED: 0 });
    assert.equal(location(next, 3).actual, 'releases/' + runningVersions.get(servers[3]!));
    assert.deepEqual(location(next, 4).previous, {
      actual: location(first, 4).actual,
      checkedAt: location(first, 4).checkedAt,
    });
    assert.equal(location(next, 4).actual, null);
    assert.equal(reads.length, 10);
    const history = (await viewer.get(path).query({ environmentId }).expect(200)).body.data;
    assert.equal(history.reports.length, 2);
    assert.deepEqual(history.latest, next);
    assert.deepEqual((await viewer.get(path + '/' + first.id).expect(200)).body.data, first);
    await viewer.get(path.replace(serviceId, otherService) + '/' + first.id).expect(404);
    assert.equal(reads.length, 10);
    assert.equal((await db.selectFrom('deployment_records').selectAll().execute()).length, 6);
    const audit = await db
      .selectFrom('audit_logs')
      .select('id')
      .where('action', '=', 'service.version.check')
      .execute();
    assert.equal(audit.length, 2);
    // Once operators assign an explicit group, earlier releases on removed hosts remain historical only.
    const group = randomUUID();
    await db
      .insertInto('server_groups')
      .values({ id: group, name: 'Selected hosts', created_at: now })
      .execute();
    await db
      .insertInto('server_group_members')
      .values({ group_id: group, server_id: servers[2]!, created_at: now })
      .execute();
    const assign = async (value: string | null) => {
      await db
        .updateTable('environments')
        .set({ default_target_selection_json: value })
        .where('id', '=', environmentId)
        .execute();
    };
    await assign(JSON.stringify({ ...selection, serverIds: [], groupIds: [group] }));
    const groupRun = await run();
    assert.deepEqual(
      groupRun.targets.map((t) => t.serverId),
      [servers[2]],
    );
    assert.equal(reads.length, 11);
    await api
      .post(path)
      .send({ environmentId, serverIds: [servers[0]] })
      .expect(400);
    await db.deleteFrom('server_group_members').where('group_id', '=', group).execute();
    const empty = (await viewer.get(path).query({ environmentId }).expect(200)).body.data;
    assert.equal(empty.targets.length, 0);
    await api.post(path).send({ environmentId }).expect(400);
    assert.equal(reads.length, 11);
    assert.deepEqual((await viewer.get(path + '/' + first.id).expect(200)).body.data, first);
    // Removing the assignment entirely enables graph services to fall back to their five release locations.
    await assign(null);
    const fallback = (await viewer.get(path).query({ environmentId }).expect(200)).body.data;
    assert.equal(fallback.targets.length, 5);
    // A changed host identity invalidates an in-flight result, and a second click cannot start another check.
    let entered!: () => void, resume!: () => void;
    const started = new Promise<void>((resolve) => {
      entered = resolve;
    });
    const gate = new Promise<void>((resolve) => {
      resume = resolve;
    });
    sshFixture.duringRead = async () => {
      entered();
      await gate;
    };
    const pending = run([servers[0]!]);
    await started;
    try {
      await api
        .post(path)
        .send({ environmentId, serverIds: [servers[0]] })
        .expect(409);
      await db
        .updateTable('servers')
        .set({ host_key_fingerprint: 'b'.repeat(64) })
        .where('id', '=', servers[0]!)
        .execute();
    } finally {
      resume();
    }
    const changed = await pending;
    const invalidated = location(changed, 0);
    assert.equal(invalidated.status, 'UNKNOWN');
    assert.equal(invalidated.actual, null);
    assert.equal(invalidated.previous?.actual, 'releases/' + expected[0]);
    // A first activation or an additional path can appear while another target is being read.
    await assign(JSON.stringify(selection));
    let activate: Promise<void> | undefined;
    sshFixture.duringRead = () =>
      (activate ??= (async () => {
        await fixtureRelease(servers[5]!, environmentId, randomUUID(), now + 200);
        await fixtureRelease(servers[2]!, environmentId, randomUUID(), now + 200, '/srv/second');
      })());
    const newLocations = await run([servers[0]!, servers[2]!, servers[5]!]);
    assert.equal(location(newLocations, 0).status, 'MATCH');
    assert.equal(location(newLocations, 2).status, 'UNKNOWN');
    assert.equal(location(newLocations, 5).status, 'UNKNOWN');
    assert.equal(location(newLocations, 2).actual, null);
    assert.equal(location(newLocations, 5).expectedRecordId, null);
    delete sshFixture.duringRead;
    await checkStandaloneVersion(db, {
      projectId,
      serviceId,
      environmentId,
      serverId: servers[1]!,
      recordId: releases[1]!,
      userId: actor.id,
    });
    await db
      .updateTable('services')
      .where('id', '=', serviceId)
      .set({ archived_at: now + 1 })
      .execute();
    await api.get(path + '/' + first.id).expect(404);
  } finally {
    await app?.close();
    for (const [k, v] of previous) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
    await rm(directory, { recursive: true, force: true });
  }
}
test('SQLite verifies the selected service environment against each target release and preserves earlier observations', () =>
  verify());
test(
  'PostgreSQL verifies the selected service environment against each target release and preserves earlier observations',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, verify),
);
