import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { ConflictException } from '@nestjs/common';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { GraphCanvas } from '../modules/execution-graphs/execution-graph-definition';
import { flowTarget } from './helpers/flow-target';

test('SQLite FLOW_V2 pins the server and plans five named artifacts for command delivery', async (t) => {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-simplified-run-'));
  const password = randomBytes(16).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(directory, 'test.db'),
    DATA_DIR: directory,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    WORKER_ENABLED: 'false',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { RepositoryMetadataService } =
    await import('../modules/projects/repository-metadata.service.js');
  const { PipelinesService } = await import('../modules/pipelines/pipelines.service.js');
  const { SimplifiedFlowRunService } =
    await import('../modules/execution-graphs/simplified-flow-run.service.js');
  const app = (
    await Test.createTestingModule({ imports: [AppModule] }).compile()
  ).createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    await app.init();
    const api = request.agent(app.getHttpServer());
    const root = '/api/v1';
    const post = async (path: string, value: object) =>
      (
        await api
          .post(root + path)
          .send(value)
          .expect(201)
      ).body.data;
    await post('/auth/login', { username: 'root', password });
    const a = await flowTarget(api);
    const b = await flowTarget(api, false, '127.0.0.2');
    const project = await post('/projects', { name: 'Fixture', slug: 'fixture' });
    const path = '/projects/' + project.id;
    const graph = path + '/execution-graph';
    const repository = await post(path + '/repositories', {
      name: 'App',
      cloneUrl: 'https://example.invalid/app.git',
    });
    const service = await post(path + '/services', { name: 'App', slug: 'app' });
    const outputs = await Promise.all(
      [
        ['Frontend', 'fixture/front', 'DOCKER_IMAGE'],
        ['Backend', 'fixture/back', 'DOCKER_IMAGE'],
        ['Compose file', 'compose-file', 'FILE', './app/compose.yaml'],
        ['Frontend dist', 'frontend-dist', 'DIRECTORY', './app/frontend/dist'],
        ['Backend dist', 'backend-dist', 'DIRECTORY', './app/backend/dist'],
      ].map(([name, slug, kind, relativePath]) =>
        post(path + '/artifact-definitions', { name, slug, kind, relativePath }),
      ),
    );
    t.mock.method(app.get(RepositoryMetadataService), 'planGraphCheckout', async () => ({
      repositoryId: repository.id,
      repositoryName: 'App',
      ref: 'refs/heads/main',
      branch: 'main',
      commitSha: 'd'.repeat(40),
      fullClone: false,
      access: { clone_url: 'https://example.invalid/app.git', credential_id: null },
    }));
    const releases = t.mock.method(app.get(PipelinesService), 'previewArtifactDeployPlan');

    const canvas: GraphCanvas = {
      model: 'FLOW_V2',
      nodes: [
        {
          id: 'start',
          name: '构建与发布',
          type: 'START',
          start: {
            execution: { serverId: a },
            sources: [{ id: 'monorepo', repositoryId: repository.id }],
            release: { serviceId: service.id },
            artifacts: ['FRONTEND', 'BACKEND', 'COMPOSE', 'FRONTEND_DIR', 'BACKEND_DIR'].map(
              (key, index) => ({ key, artifactDefinitionId: outputs[index].id }),
            ),
          },
        },
        { id: 'checkout', name: '检出', type: 'CHECKOUT' },
        {
          id: 'front-image',
          name: '构建前端',
          type: 'BUILD',
          build: { repoPath: 'app/frontend', dockerfilePath: 'Dockerfile' },
        },
        {
          id: 'back-image',
          name: '构建后端',
          type: 'BUILD',
          build: { repoPath: 'app/backend', dockerfilePath: 'Dockerfile' },
        },
        {
          id: 'release',
          name: '发布',
          type: 'SHELL',
          shell: { command: 'test -s "$VEYOPS_ARTIFACT_COMPOSE"' },
        },
        {
          id: 'end',
          name: '结束',
          type: 'END',
          finish: {
            workspaceRetention: 'ALWAYS_CLEAN',
            artifacts: outputs.map(({ id }, index) => ({
              artifactDefinitionId: id,
              buildNodeId: ['front-image', 'back-image'][index],
            })),
          },
        },
      ],
      edges: [
        { from: 'start', to: 'checkout' },
        { from: 'checkout', to: 'front-image' },
        { from: 'checkout', to: 'back-image' },
        { from: 'front-image', to: 'release' },
        { from: 'back-image', to: 'release' },
        { from: 'release', to: 'end' },
      ],
      endpoints: [{ startId: 'start', endId: 'end' }],
      templates: [],
    };
    const draft = (await api.get(root + graph).expect(200)).body.data;
    const save = (current: GraphCanvas) =>
      api.put(root + graph + '/draft').send({
        expectedRevision: draft.revision,
        definition: { canvas: current },
      });
    const split = structuredClone(canvas);
    Object.assign(split.nodes[0]!.start!.release!, { targets: { serverIds: [b] } });
    await save(split).expect(400);
    Object.assign(split.nodes[0]!.start!.execution!, { location: 'MANAGER' });
    await save(split).expect(400);
    const saved = (await save(canvas).expect(200)).body.data;
    const { publishedVersion: version } = await post(graph + '/publish', {
      expectedRevision: saved.revision,
    });
    const args = { version };
    const endpoint = graph + '/flows/start';
    const preview = await post(endpoint + '/preview', args);
    assert.equal(preview.simplified.location, 'TARGET');
    assert.equal(preview.simplified.serverId, a);
    assert.equal(preview.simplified.workspaceRetention, 'ALWAYS_CLEAN');
    assert.equal(preview.simplified.release, undefined);
    assert.deepEqual(
      preview.simplified.artifactInputs.map(
        ({ artifactDefinitionId, source }: { artifactDefinitionId: string; source: string }) => [
          artifactDefinitionId,
          source,
        ],
      ),
      outputs.map(({ id }) => [id, 'CURRENT']),
    );
    assert.deepEqual(
      preview.simplified.finish.images.map(
        ({ name, buildNodeId }: { name: string; buildNodeId: string }) => [name, buildNodeId],
      ),
      [
        ['fixture/front', 'front-image'],
        ['fixture/back', 'back-image'],
      ],
    );
    assert.deepEqual(
      preview.simplified.pathArtifacts.map(
        ({ relativePath }: { relativePath: string }) => relativePath,
      ),
      ['app/compose.yaml', 'app/frontend/dist', 'app/backend/dist'],
    );
    assert.equal(releases.mock.callCount(), 0);
    const firstRun = await post(endpoint + '/run', {
      ...args,
      expectedConfigurationHash: preview.configurationHash,
      expectedPlanSections: preview.planSections,
      idempotencyKey: randomUUID(),
    });

    const db = app.get(DatabaseService).db;
    await t.test(
      'two branch callbacks dispatch one successor after both builds finish',
      async () => {
        const { GraphRunnerService } =
          await import('../modules/execution-graphs/graph-runner.service.js');
        const runner = app.get(GraphRunnerService);
        const node = (key: string) =>
          db
            .selectFrom('execution_node_runs')
            .select(['id', 'task_id', 'status'])
            .where('run_id', '=', firstRun.id)
            .where('node_id', '=', key)
            .executeTakeFirstOrThrow();
        const finish = (id: string, graphOutputs: Record<string, unknown>) =>
          db
            .updateTable('tasks')
            .set({
              status: 'SUCCESS',
              finished_at: Date.now(),
              result_json: JSON.stringify({ graphOutputs }),
            })
            .where('id', '=', id)
            .execute();
        const checkout = await node('checkout');
        assert.ok(checkout.task_id);
        await finish(checkout.task_id, { workspacePath: '/tmp/veyops-fixture' });
        await runner['taskChanged'](checkout.task_id);
        const front = await node('front-image'),
          back = await node('back-image');
        assert.ok(front.task_id && back.task_id);
        assert.equal((await node('release')).task_id, null);
        await finish(front.task_id, { imageId: 'sha256:' + '1'.repeat(64) });
        await finish(back.task_id, { imageId: 'sha256:' + '2'.repeat(64) });
        await Promise.all([
          runner['taskChanged'](front.task_id),
          runner['taskChanged'](back.task_id),
        ]);
        const successor = await node('release');
        assert.ok(successor.task_id);
        await runner['taskChanged'](back.task_id);
        assert.equal((await node('release')).task_id, successor.task_id);
        const linked = await db
          .selectFrom('tasks')
          .select('id')
          .where('idempotency_key', '=', 'execution-flow:' + successor.id)
          .execute();
        assert.deepEqual(linked, [{ id: successor.task_id }]);
      },
    );
    const published = await db
      .selectFrom('execution_graph_versions')
      .select(['id', 'definition_json'])
      .where('graph_id', '=', draft.id)
      .where('version', '=', version)
      .executeTakeFirstOrThrow();
    const definition = JSON.parse(published.definition_json);
    const oldStart = definition.flows[0].nodes.find(
      ({ id }: { id: string }) => id === 'start',
    ).start;
    const oldFinish = definition.flows[0].nodes.find(
      ({ id }: { id: string }) => id === 'end',
    ).finish;
    const replaceProjection = async () =>
      db
        .updateTable('execution_graph_versions')
        .set({ definition_json: JSON.stringify(definition) })
        .where('id', '=', published.id)
        .execute();
    oldFinish.workspaceRetention = 'ALWAYS_KEEP';
    oldFinish.retention = 'RUN';
    await replaceProjection();
    const reusable = await post(endpoint + '/preview', args);
    assert.equal(reusable.simplified.workspaceRetention, 'ALWAYS_KEEP');
    assert.equal(Object.hasOwn(reusable.simplified.finish, 'retention'), false);
    const stored = await db
      .selectFrom('execution_graph_versions')
      .select('definition_json')
      .where('id', '=', published.id)
      .executeTakeFirstOrThrow();
    assert.equal(stored.definition_json, JSON.stringify(definition));
    oldStart.release.targets = { serverIds: [b] };
    await replaceProjection();
    const incompatible = (
      await api
        .post(root + endpoint + '/preview')
        .send(args)
        .expect(400)
    ).body;
    assert.match(incompatible.error.message, /引用产物/);
    delete oldStart.release.targets;
    oldStart.execution = { location: 'MANAGER' };
    await replaceProjection();
    await api.get(root + graph + '/versions/' + version).expect(200);
    await api
      .post(root + endpoint + '/preview')
      .send(args)
      .expect(400);

    delete canvas.nodes[0]!.start!.execution;
    const runtimeDraft = (
      await api
        .put(root + graph + '/draft')
        .send({
          expectedRevision: saved.revision,
          definition: { canvas },
        })
        .expect(200)
    ).body.data;
    const runtimeRelease = await post(graph + '/publish', {
      expectedRevision: runtimeDraft.revision,
    });
    const runtimeVersion = runtimeRelease.publishedVersion;
    const defaults = await post(endpoint + '/run-defaults', {
      version: runtimeVersion,
      idempotencyKey: randomUUID(),
    });
    assert.equal(defaults.outcome, 'NEEDS_CONFIRMATION');
    const parameters = { version: runtimeVersion, inputs: { serverIds: [b, a] } };
    const batch = await post(endpoint + '/preview-targets', parameters);
    assert.deepEqual(
      batch.targets.map(
        ({
          serverId,
          preview,
        }: {
          serverId: string;
          preview: { simplified: { serverId: string } };
        }) => [serverId, preview.simplified.serverId],
      ),
      [a, b].sort().map((id) => [id, id]),
    );
    const startBatch = {
      ...parameters,
      expectedConfigurationHash: batch.configurationHash,
      idempotencyKey: randomUUID(),
    };
    const planner = app.get(SimplifiedFlowRunService);
    const confirm = planner.confirm.bind(planner);
    const failed = t.mock.method(
      planner,
      'confirm',
      async (...params: Parameters<typeof confirm>) => {
        const placement = params[1].placement;
        if (placement.location === 'TARGET' && placement.target.id === [a, b].sort().at(-1))
          throw new ConflictException('测试目标已变化');
        return confirm(...params);
      },
    );
    await api
      .post(root + endpoint + '/run-targets')
      .send(startBatch)
      .expect(409);
    const queued = () =>
      db
        .selectFrom('execution_flow_runs')
        .select(['id', 'execution_server_id'])
        .where('project_id', '=', project.id)
        .where('version', '=', runtimeVersion)
        .execute();
    assert.deepEqual(await queued(), []);
    failed.mock.restore();

    const started = await post(endpoint + '/run-targets', startBatch);
    // Pre-upgrade manual fanout can be reconstructed on an exact replay, without dispatching again.
    await db.deleteFrom('release_batches').where('id', '=', started.batchId).execute();
    assert.deepEqual(await post(endpoint + '/run-targets', startBatch), started);
    assert.deepEqual(
      (await queued()).map((row) => [row.execution_server_id, row.id]).sort(),
      started.runs.map(({ serverId, runId }: { serverId: string; runId: string }) => [
        serverId,
        runId,
      ]),
    );
    await api
      .post(root + endpoint + '/run-targets')
      .send({ ...startBatch, inputs: { serverIds: [a] } })
      .expect(409);

    canvas.nodes[0]!.start!.execution = { serverIds: [a, b] };
    const c = await flowTarget(api, false, '127.0.0.3');
    const three = { version: runtimeVersion, inputs: { serverIds: [a, b, c] } };
    const checked = await post(endpoint + '/preview-targets', three);
    const group = await post(endpoint + '/run-targets', {
      ...three,
      expectedConfigurationHash: checked.configurationHash,
      idempotencyKey: randomUUID(),
    });
    const batchPath = graph + '/batches/' + group.batchId;
    const members = (await api.get(root + batchPath).expect(200)).body.data.members as {
      id: string;
      serverId: string;
    }[];
    assert.equal(members.length, 3);
    const failedMember = members.find((m) => m.serverId === b)!;
    for (const m of members)
      await db
        .updateTable('execution_flow_runs')
        .set({ status: m === failedMember ? 'FAILED' : 'SUCCESS' })
        .where('id', '=', m.id)
        .execute();
    await api
      .post(
        root +
          batchPath +
          '/members/' +
          members.find((m) => m.serverId === a)!.id +
          '/preview-retry',
      )
      .send({})
      .expect(409);
    const retryPath = batchPath + '/members/' + failedMember.id;
    const retryPreview = await post(retryPath + '/preview-retry', {});
    const retryRequest = { expectedConfigurationHash: retryPreview.configurationHash };
    const next = await post(retryPath + '/retry', retryRequest);
    assert.deepEqual(await post(retryPath + '/retry', retryRequest), next);
    const savedGroup = (await api.get(root + batchPath).expect(200)).body.data.members as {
      id: string;
      previousId: string | null;
      serverId: string;
      attempt: number;
    }[];
    assert.deepEqual(
      savedGroup.filter((m) => m.attempt > 1).map((m) => [m.serverId, m.previousId, m.id]),
      [[b, failedMember.id, next.runId]],
    );
    const center = (await api.get(root + '/tasks/center?limit=100').expect(200)).body.data.items;
    assert.deepEqual(
      center
        .filter((entry: { batchId?: string }) => entry.batchId === group.batchId)
        .map((entry: { id: string }) => entry.id)
        .sort(),
      savedGroup.map((member) => member.id).sort(),
    );
    await t.test(
      'batch history exposes the archived workspace ID and producing run from the member snapshot',
      async () => {
        const archived = { artifactId: randomUUID(), runId: randomUUID(), sources: [] };
        const row = await db
          .selectFrom('execution_flow_runs')
          .select('inputs_json')
          .where('id', '=', next.runId)
          .executeTakeFirstOrThrow();
        const snapshot = JSON.parse(row.inputs_json);
        snapshot.simplified.workspaceSource = archived;
        await db
          .updateTable('execution_flow_runs')
          .set({ inputs_json: JSON.stringify(snapshot) })
          .where('id', '=', next.runId)
          .execute();
        try {
          const detail = (await api.get(root + batchPath).expect(200)).body.data;
          const actual = detail.members.find((m: { id: string }) => m.id === next.runId);
          assert.deepEqual(
            actual.inputs.find((i: { id: string }) => i.id === archived.artifactId),
            { id: archived.artifactId, name: '历史工作区', sourceRunId: archived.runId },
          );
        } finally {
          await db
            .updateTable('execution_flow_runs')
            .set({ inputs_json: row.inputs_json })
            .where('id', '=', next.runId)
            .execute();
        }
      },
    );
    const fixedDraft = await api
      .put(root + graph + '/draft')
      .send({
        expectedRevision: runtimeDraft.revision,
        definition: { canvas },
      })
      .expect(200);
    const fixedRelease = await post(graph + '/publish', {
      expectedRevision: fixedDraft.body.data.revision,
    });
    const fixedArgs = { version: fixedRelease.publishedVersion };
    const fixedBatch = await post(endpoint + '/preview-targets', fixedArgs);
    assert.deepEqual(
      fixedBatch.targets.map(({ serverId }: { serverId: string }) => serverId),
      [a, b].sort(),
    );
    await api
      .post(root + endpoint + '/preview-targets')
      .send({ ...fixedArgs, inputs: { serverIds: [a] } })
      .expect(400);
    await api
      .post(root + endpoint + '/preview')
      .send({ ...fixedArgs, inputs: { serverIds: [a] } })
      .expect(400);

    await t.test('旧受管发布不能通过省略产物配置再次发布', async () => {
      const legacy = structuredClone(canvas);
      delete legacy.nodes[0]!.start!.artifacts;
      delete legacy.nodes.at(-1)!.finish!.artifacts;
      const oldRelease = legacy.nodes.find(({ id }) => id === 'release')!;
      oldRelease.type = 'DEPLOY_ARTIFACT';
      delete oldRelease.shell;
      oldRelease.deploy = { method: 'COMPOSE' };
      const historicalDraft = await api
        .put(root + graph + '/draft')
        .send({
          expectedRevision: fixedDraft.body.data.revision,
          definition: { canvas: legacy },
        })
        .expect(200);
      const refused = await api
        .post(root + graph + '/publish')
        .send({ expectedRevision: historicalDraft.body.data.revision })
        .expect(400);
      assert.match(refused.body.error.message, /使用命令节点/);
    });
  } finally {
    await app.close();
    await rm(directory, { recursive: true, force: true });
  }
});
