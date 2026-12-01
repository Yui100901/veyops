import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { GraphCanvas } from '../modules/execution-graphs/execution-graph-definition';
import { operationProjectId } from '../modules/projects/project-guards';
import { flowTarget } from './helpers/flow-target';

function canvas(serviceId?: string): GraphCanvas {
  return {
    model: 'FLOW_V2',
    nodes: [
      {
        id: 'start',
        type: 'START',
        name: '执行维护',
        ...(serviceId && { start: { release: { serviceId } } }),
      },
      {
        id: 'shell',
        type: 'FUNCTION',
        name: '准备',
        operation: 'SHELL',
        shell: { command: 'printf fixture > ready.txt' },
      },
      ...(serviceId
        ? [
            {
              id: 'release',
              type: 'FUNCTION' as const,
              name: '发布服务',
              operation: 'SHELL' as const,
              shell: { command: 'test -f ready.txt' },
            },
          ]
        : []),
      { id: 'end', type: 'END', name: '完成' },
    ],
    edges: [
      { from: 'start', to: 'shell' },
      ...(serviceId
        ? [
            { from: 'shell', to: 'release' },
            { from: 'release', to: 'end' },
          ]
        : [{ from: 'shell', to: 'end' }]),
    ],
    endpoints: [{ startId: 'start', endId: 'end' }],
    templates: [],
  };
}

test('operation plans use immutable canonical graph projections without polluting project versions', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-shared-operation-graphs-'));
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
  const app = (
    await Test.createTestingModule({ imports: [AppModule] }).compile()
  ).createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    await app.init();
    const api = request.agent(app.getHttpServer());
    const prefix = '/api/v1';
    const post = async (path: string, data: object) =>
      (
        await api
          .post(prefix + path)
          .send(data)
          .expect(201)
      ).body.data;
    const get = async (path: string) => (await api.get(prefix + path).expect(200)).body.data;
    await post('/auth/login', { username: 'root', password });
    const [a, b] = [await flowTarget(api), await flowTarget(api, false, '127.0.0.2')];
    const db = app.get(DatabaseService).db;
    const project = await post('/projects', { name: 'Shared Graph Fixture', slug: 'shared-graph' });
    const graphPath = `/projects/${project.id}/execution-graph`;
    const service = await post(`/projects/${project.id}/services`, { name: 'App', slug: 'app' });
    const serverIds = [a, b];
    const { targetHash } = await post('/commands/preview', { serverIds });
    const selection = { serverIds, expectedTargetHash: targetHash, confirmed: true, version: 1 };
    const standalone = await post('/operation-plans', { name: 'Standalone', canvas: canvas() });
    const standalonePath = `/operation-plans/${standalone.id}`;
    const standalonePreview = await post(standalonePath + '/preview', selection);
    assert.equal(standalonePreview.graph.targets.length, 2);
    assert.deepEqual(
      (await get('/projects')).map(({ id }: { id: string }) => id),
      [project.id],
    );
    await api.get(prefix + `/projects/${operationProjectId}/execution-graph`).expect(404);
    const confirmed = {
      ...selection,
      expectedConfigurationHash: standalonePreview.graph.configurationHash,
      idempotencyKey: randomUUID(),
    };
    const standaloneRuns = await post(standalonePath + '/run', confirmed);
    assert.equal(standaloneRuns.projectId, operationProjectId);
    assert.equal(standaloneRuns.runs.length, 2);
    assert.deepEqual(await post(standalonePath + '/run', confirmed), standaloneRuns);
    const first = standaloneRuns.runs[0]!;
    const detail = await get(`/projects/${operationProjectId}/execution-graph/runs/${first.runId}`);
    assert.equal(detail.flowName, 'Standalone');
    assert.deepEqual(detail.operationPlan, { id: standalone.id, version: 1 });
    assert.equal(detail.simplified.serverId, first.serverId);
    assert.equal(
      detail.definition.nodes.some(({ type }: { type: string }) => type === 'SHELL'),
      true,
    );
    assert.equal(
      detail.nodes.some(({ status }: { status: string }) => status === 'QUEUED'),
      true,
    );

    const scoped = await post('/operation-plans', {
      name: 'Scoped release',
      projectId: project.id,
      canvas: canvas(service.id),
    });
    const scopedPath = `/operation-plans/${scoped.id}`;
    const scopedPreview = await post(scopedPath + '/preview', selection);
    for (const { serverId, preview } of scopedPreview.graph.targets) {
      assert.equal(preview.simplified.serverId, serverId);
      assert.ok(
        preview.scripts.some(
          (step: { nodeId: string; serverId: string }) =>
            step.nodeId === 'release' && step.serverId === serverId,
        ),
      );
    }
    const scopedRuns = await post(scopedPath + '/run', {
      ...selection,
      expectedConfigurationHash: scopedPreview.graph.configurationHash,
      idempotencyKey: randomUUID(),
    });
    assert.equal(scopedRuns.projectId, project.id);
    const scopedRun = await get(graphPath + '/runs/' + scopedRuns.runs[0]!.runId);
    assert.equal(
      scopedRun.definition.nodes.find(({ type }: { type: string }) => type === 'START')?.start
        ?.release?.serviceId,
      service.id,
    );
    assert.deepEqual(await get(graphPath + '/versions'), []);
    assert.deepEqual(await get(graphPath + '/runs'), []);
    const projected = await db
      .selectFrom('execution_graph_versions')
      .selectAll()
      .where('graph_id', '=', project.id)
      .executeTakeFirstOrThrow();
    assert.ok(projected.operation_plan_version_id);
    await api.get(prefix + graphPath + '/versions/' + projected.version).expect(404);
    const existing = await get(graphPath);
    const draft = (
      await api
        .put(prefix + graphPath + '/draft')
        .send({
          expectedRevision: existing.revision,
          definition: { canvas: canvas() },
        })
        .expect(200)
    ).body.data;
    assert.equal(
      (await post(graphPath + '/publish', { expectedRevision: draft.revision })).publishedVersion,
      1,
    );
  } finally {
    await app.close();
    await rm(directory, { recursive: true, force: true });
  }
});
