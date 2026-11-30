import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { ConflictException } from '@nestjs/common';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { GraphCanvas } from '../modules/execution-graphs/execution-graph-definition';
import { flowTarget } from './helpers/flow-target';

test('upstream fanout pins one receipt, checks each server, and queues all targets once', async (t) => {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-upstream-fanout-'));
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(directory, 'test.db'),
    DATA_DIR: directory,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    WORKER_ENABLED: 'false',
    VEYOPS_AUTO_DELIVERY_TRIGGERS: 'UPSTREAM,CRON',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { ArtifactPhysicalService } =
    await import('../modules/artifacts/artifact-physical.service.js');
  const { GraphTriggersService } =
    await import('../modules/execution-graphs/graph-triggers.service.js');
  const { SimplifiedFlowRunService } =
    await import('../modules/execution-graphs/simplified-flow-run.service.js');
  const { deliveryExecutionProfile, graphDeliveryEnvironment, storeDeliveryProfile } =
    await import('../modules/pipelines/delivery-execution-profile.js');
  const { PipelineDefinitionDto } = await import('../modules/pipelines/pipeline.dto.js');
  const { unversionedArtifactRepository, unversionedArtifactCommit } =
    await import('../modules/execution-graphs/graph-workspace.js');
  const app = (
    await Test.createTestingModule({ imports: [AppModule] }).compile()
  ).createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    await app.init();
    const api = request.agent(app.getHttpServer());
    const root = '/api/v1';
    const post = async (path: string, body: object) =>
      (
        await api
          .post(root + path)
          .send(body)
          .expect(201)
      ).body.data;
    await post('/auth/login', { username: 'root', password });
    const project = await post('/projects', { name: 'Pinned fanout', slug: 'pinned-fanout' });
    const projectPath = '/projects/' + project.id;
    const service = await post(projectPath + '/services', { name: 'Fixture', slug: 'fixture' });
    const graphPath = projectPath + '/execution-graph';
    const triggersPath = graphPath + '/triggers';
    const a = await flowTarget(api);
    const b = await flowTarget(api, true, '127.0.0.2');
    const c = await flowTarget(api, false, '127.0.0.3');
    const canvas: GraphCanvas = {
      model: 'FLOW_V2',
      nodes: [
        { id: 'build', name: 'Build', type: 'START', start: { execution: { serverId: a } } },
        { id: 'build-log', name: 'Build result', type: 'LOG', message: 'build finished' },
        { id: 'build-end', name: 'Build end', type: 'END' },
        {
          id: 'deploy',
          name: 'Deploy',
          type: 'START',
          start: {
            execution: { serverIds: [b, c] },
            release: {
              serviceId: service.id,
              useUpstreamArtifact: true,
              upstreamArtifactName: 'workspace',
            },
          },
        },
        {
          id: 'release',
          name: 'Publish files',
          type: 'DEPLOY_ARTIFACT',
          deploy: { method: 'FILE' },
        },
        { id: 'deploy-end', name: 'Deploy end', type: 'END' },
      ],
      edges: [
        { from: 'build', to: 'build-log' },
        { from: 'build-log', to: 'build-end' },
        { from: 'deploy', to: 'release' },
        { from: 'release', to: 'deploy-end' },
      ],
      endpoints: [
        { startId: 'build', endId: 'build-end' },
        { startId: 'deploy', endId: 'deploy-end' },
      ],
      templates: [],
    };
    const draft = (await api.get(root + graphPath).expect(200)).body.data;
    const saved = (
      await api
        .put(root + graphPath + '/draft')
        .send({ expectedRevision: draft.revision, definition: { canvas } })
        .expect(200)
    ).body.data;
    const { publishedVersion: version } = await post(graphPath + '/publish', {
      expectedRevision: saved.revision,
    });
    const rule = {
      name: 'Publish after build',
      flowId: 'deploy',
      version,
      enabled: true,
      kind: 'UPSTREAM',
      upstreamFlowId: 'build',
      upstreamStatus: 'SUCCESS',
    };
    const preflight = async () =>
      (
        await api
          .post(root + triggersPath + '/preflight')
          .send(rule)
          .expect(200)
      ).body.data;
    const authorizeC = (enabled: boolean) =>
      api
        .patch(root + '/servers/' + c + '/automatic-execution')
        .send({ enabled })
        .expect(200);
    const blocked = await preflight();
    assert.equal(blocked.eligible, false);
    assert.match(blocked.issue.message, /127\.0\.0\.3.*自动执行授权/);
    await authorizeC(true);
    assert.equal((await preflight()).eligible, true);
    const { id: triggerId } = await post(triggersPath, rule);

    const database = app.get(DatabaseService).db;
    const physical = app.get(ArtifactPhysicalService);
    t.mock.method(physical, 'verify', async () => ({ status: 'AVAILABLE' as const }));
    t.mock.method(physical, 'verifyPathSelection', async () => {});
    const definition = Object.assign(new PipelineDefinitionDto(), {
      repositoryId: unversionedArtifactRepository,
      buildLocation: 'TARGET' as const,
      artifactType: 'FILE' as const,
    });
    const commit = unversionedArtifactCommit;
    const environmentId = graphDeliveryEnvironment(project.id).id;
    async function buildWithArtifact(name = 'workspace') {
      const { runId } = await post(graphPath + '/flows/build/run-defaults', {
        version,
        idempotencyKey: randomUUID(),
      });
      const { created_by: userId } = await database
        .selectFrom('execution_flow_runs')
        .select('created_by')
        .where('id', '=', runId)
        .where('status', '=', 'SUCCESS')
        .executeTakeFirstOrThrow();
      const id = randomUUID();
      const taskId = randomUUID();
      const buildId = randomUUID();
      const time = Date.now();
      const path = `/fixture/workspace/${runId}`;
      const profile = deliveryExecutionProfile(
        project.id,
        service.id,
        runId,
        version,
        'Fixture artifact',
        definition,
        [],
      );
      await database.transaction().execute(async (tx) => {
        await storeDeliveryProfile(tx, profile, userId);
        await tx
          .insertInto('tasks')
          .values({
            id: taskId,
            task_type: 'PIPELINE',
            status: 'SUCCESS',
            name: 'Snapshot',
            created_by: userId,
            payload_json: JSON.stringify({ pipeline: { definition, mode: 'BUILD_ONLY' } }),
            created_at: time,
            updated_at: time,
          })
          .execute();
        await tx
          .insertInto('task_targets')
          .values({
            id: randomUUID(),
            task_id: taskId,
            server_id: a,
            server_name_snapshot: 'Source A',
            host_snapshot: '127.0.0.1',
            status: 'SUCCESS',
          })
          .execute();
        await tx
          .insertInto('pipeline_runs')
          .values({
            id: buildId,
            task_id: taskId,
            pipeline_id: profile.id,
            pipeline_version_id: profile.versionId,
            project_id: project.id,
            service_id: service.id,
            environment_id: environmentId,
            git_ref: commit,
            commit_sha: commit,
            build_location_snapshot: 'TARGET',
            artifact_type_snapshot: 'FILE',
            created_at: time,
          })
          .execute();
        await tx
          .insertInto('artifacts')
          .values({
            id,
            pipeline_run_id: buildId,
            project_id: project.id,
            service_id: service.id,
            graph_run_id: runId,
            artifact_type: 'FILE',
            artifact_name: name,
            artifact_kind: 'DIRECTORY',
            storage_type: 'REMOTE_FILE',
            storage_key: path,
            server_id: a,
            verification_status: 'AVAILABLE',
            physical_json: JSON.stringify({
              location: 'SERVER_PATH',
              kind: 'DIRECTORY',
              owner: 'MANAGED',
              serverId: a,
              path,
            }),
            created_at: time,
          })
          .execute();
      });
      return { runId, artifactId: id };
    }
    const store = app.get(GraphTriggersService);
    const events = async () =>
      (await api.get(root + triggersPath + '/' + triggerId + '/events').expect(200)).body.data;
    const eventFor = async (id: string) =>
      (await events()).find(({ eventId }: { eventId: string }) => eventId === id);
    const downstream = () =>
      database
        .selectFrom('execution_flow_runs')
        .select('id')
        .where('project_id', '=', project.id)
        .where('flow_id', '=', 'deploy')
        .execute();

    const unavailable = await buildWithArtifact('unexpected-name');
    await store.tick();
    assert.equal((await eventFor(unavailable.runId)).status, 'REJECTED');
    assert.equal((await downstream()).length, 0);

    const forbidden = await buildWithArtifact();
    await authorizeC(false);
    await store.tick();
    const denied = await eventFor(forbidden.runId);
    assert.equal(denied.status, 'REJECTED');
    assert.match(denied.error, /127\.0\.0\.3.*自动执行授权/);
    assert.equal((await downstream()).length, 0);
    await authorizeC(true);

    const contested = await buildWithArtifact();
    const planner = app.get(SimplifiedFlowRunService);
    const confirm = planner.confirm.bind(planner);
    const race = t.mock.method(planner, 'confirm', async (...args: Parameters<typeof confirm>) => {
      const placement = args[1].placement;
      if (placement.location === 'TARGET' && placement.target.id === [b, c].sort().at(-1))
        throw new ConflictException('Target changed during confirmation');
      return confirm(...args);
    });
    try {
      await store.tick();
      const rejected = await eventFor(contested.runId);
      assert.equal(rejected.status, 'REJECTED');
      assert.match(rejected.error, /Target changed during confirmation/);
      assert.equal((await downstream()).length, 0);
    } finally {
      race.mock.restore();
    }

    const upstream = await buildWithArtifact();
    await Promise.all([store.tick(), store.tick()]);
    await store.tick();
    const event = await eventFor(upstream.runId);
    assert.equal(event.status, 'QUEUED');
    assert.equal(event.metadata.upstreamArtifactId, upstream.artifactId);
    assert.equal(event.runs.length, 2);
    assert.deepEqual(
      event.runs.map(({ serverId }: { serverId: string }) => serverId).sort(),
      [b, c].sort(),
    );
    assert.ok(event.runs.some(({ runId }: { runId: string }) => runId === event.runId));
    assert.equal((await downstream()).length, 2);
    assert.equal((await events()).length, 4);
    for (const { runId, serverId } of event.runs) {
      const run = (await api.get(root + graphPath + '/runs/' + runId).expect(200)).body.data;
      assert.equal(run.triggerType, 'UPSTREAM');
      assert.equal(run.trigger.upstreamRunId, upstream.runId);
      assert.equal(run.simplified.release.artifactId, upstream.artifactId);
      assert.deepEqual(run.simplified.release.serverIds, [serverId]);
    }
  } finally {
    await app.close();
    await rm(directory, { recursive: true, force: true });
  }
});
