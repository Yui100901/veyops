import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test, { type TestContext } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { graphAgent } from './helpers/graph-gateway';
import { flowTarget } from './helpers/flow-target';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

interface BatchPreview {
  configurationHash: string;
  targets: {
    serverId: string;
    preview: { configurationHash: string; checkouts: { commitSha: string }[] };
  }[];
}

async function checkBatch(t: TestContext, postgres?: string) {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-preview-'));
  const password = randomBytes(16).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: postgres ? 'postgres' : 'sqlite',
    ...(postgres
      ? { DATABASE_URL: postgres }
      : { DATABASE_PATH: join(directory, 'fixture.sqlite') }),
    DATA_DIR: directory,
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { RepositoryMetadataService } =
    await import('../modules/projects/repository-metadata.service.js');
  const { SimplifiedFlowRunService } =
    await import('../modules/execution-graphs/simplified-flow-run.service.js');
  const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    await app.init();
    const api = await graphAgent(t, app);
    const post = async (path: string, body: object) =>
      (await api.post(path).send(body).expect(201)).body.data;
    const root = '/api/v1';
    await post(root + '/auth/login', { username: 'root', password });
    const a = await flowTarget(api);
    const b = await flowTarget(api, false, '127.0.0.2');
    const project = await post(root + '/projects', { name: 'Preview', slug: 'preview' });
    const projectPath = root + '/projects/' + project.id;
    const graph = projectPath + '/execution-graph';
    const repository = await post(projectPath + '/repositories', {
      name: 'source',
      cloneUrl: 'https://example.invalid/source.git',
    });
    let revision = 'd'.repeat(40);
    const checkout = t.mock.method(
      app.get(RepositoryMetadataService),
      'planGraphCheckout',
      async () => ({
        repositoryId: repository.id,
        repositoryName: 'source',
        commitSha: revision,
        ref: 'refs/heads/main',
        branch: 'main',
        fullClone: false,
        access: { clone_url: 'https://example.invalid/source.git', credential_id: null },
      }),
    );
    const initial = (await api.get(graph).expect(200)).body.data;
    const canvas = {
      model: 'FLOW_V2',
      nodes: [
        {
          id: 'start',
          type: 'START',
          name: 'Release',
          start: { sources: [{ id: 'source', repositoryId: repository.id }] },
        },
        { id: 'checkout', type: 'CHECKOUT', name: 'Checkout' },
        { id: 'end', type: 'END', name: 'Finish', finish: { workspaceRetention: 'ALWAYS_CLEAN' } },
      ],
      edges: [
        { from: 'start', to: 'checkout' },
        { from: 'checkout', to: 'end' },
      ],
      endpoints: [{ startId: 'start', endId: 'end' }],
      templates: [],
    };
    const saved = (
      await api
        .put(graph + '/draft')
        .send({
          expectedRevision: initial.revision,
          definition: { canvas },
        })
        .expect(200)
    ).body.data;
    const release = await post(graph + '/publish', { expectedRevision: saved.revision });
    const flow = graph + '/flows/start';
    const sorted = [a, b].sort();
    const input = { version: release.publishedVersion, inputs: { serverIds: [b, a] } };
    const preview = (): Promise<BatchPreview> => post(flow + '/preview-targets', input);
    const confirm = (plan: BatchPreview) => ({
      ...input,
      expectedConfigurationHash: plan.configurationHash,
      expectedTargetHashes: Object.fromEntries(
        plan.targets.map(({ serverId, preview: target }) => [serverId, target.configurationHash]),
      ),
      idempotencyKey: randomUUID(),
    });
    const db = app.get(DatabaseService).db;
    const runs = () =>
      db
        .selectFrom('execution_flow_runs')
        .select('id')
        .where('project_id', '=', project.id)
        .execute();
    const stream = async () => {
      const response = await api.post(flow + '/preview-targets/stream').send(input);
      assert.match(response.type, /ndjson/);
      return response.text
        .trim()
        .split('\n')
        .map((line: string) => JSON.parse(line));
    };
    const before = checkout.mock.callCount();
    const plan = await preview();
    assert.equal(checkout.mock.callCount() - before, 1);
    assert.deepEqual(
      plan.targets.map((entry) => entry.serverId),
      sorted,
    );
    assert.deepEqual(
      plan.targets.map((entry) => entry.preview.checkouts[0]!.commitSha),
      [revision, revision],
    );
    const events = await stream();
    assert.deepEqual(
      events.filter((e) => e.type === 'progress').map((e) => e.completed),
      [0, 1, 2],
    );
    assert.deepEqual(events.at(-1), { type: 'result', data: plan });
    const originalRequest = confirm(plan);
    const affected = async (expected: string[]) => {
      const response = await api.post(flow + '/run-targets').send(originalRequest);
      assert.ok(response.status >= 400 && response.status < 500, response.text);
      assert.deepEqual(
        response.body.error.details.targetFailures.map((f: { serverId: string }) => f.serverId),
        expected,
      );
      assert.deepEqual(await runs(), []);
    };
    const original = await db
      .selectFrom('servers')
      .select(['host_key_fingerprint', 'credential_id'])
      .where('id', '=', b)
      .executeTakeFirstOrThrow();
    await db
      .updateTable('servers')
      .set({ host_key_fingerprint: 'b'.repeat(64) })
      .where('id', '=', b)
      .execute();
    await affected([b]);
    await db
      .updateTable('servers')
      .set({ ...original, credential_id: null })
      .where('id', '=', b)
      .execute();
    await affected([b]);
    const failedEvents = await stream();
    const failedTarget = failedEvents.find(
      (event) => event.type === 'progress' && event.failure,
    )?.failure;
    assert.equal(failedTarget?.serverId, b);
    assert.ok(failedTarget?.message);
    assert.equal(failedEvents.at(-1)?.type, 'error');
    assert.deepEqual(failedEvents.at(-1)?.failures, [failedTarget]);
    if (process.env.VEYOPS_TEST_GRAPH_GATEWAY)
      assert.deepEqual(failedEvents.at(-1)?.targets?.map((entry: { serverId: string }) => entry.serverId), [a]);
    await db.updateTable('servers').set(original).where('id', '=', b).execute();
    assert.ok(original.credential_id);
    await db
      .updateTable('credentials')
      .set({ status: 'DISABLED' })
      .where('id', '=', original.credential_id)
      .execute();
    await affected([b]);
    await db
      .updateTable('credentials')
      .set({ status: 'ACTIVE' })
      .where('id', '=', original.credential_id)
      .execute();
    // A configuration writer can finish after this target was checked but before the batch commits.
    const planner = app.get(SimplifiedFlowRunService);
    const verify = planner.verifyPlannedInputs.bind(planner);
    for (const change of [
      () =>
        db
          .updateTable('servers')
          .set({ host_key_fingerprint: 'c'.repeat(64) })
          .where('id', '=', b)
          .execute(),
      () =>
        api
          .patch(root + '/credentials/' + original.credential_id)
          .send({ secret: { password: randomUUID() } })
          .expect(200),
    ]) {
      const raced = t.mock.method(
        planner,
        'verifyPlannedInputs',
        async (...args: Parameters<typeof verify>) => {
          await verify(...args);
          if (args[1].placement.location === 'TARGET' && args[1].placement.target.id === b)
            await change();
        },
      );
      try {
        await affected([b]);
      } finally {
        raced.mock.restore();
        await db.updateTable('servers').set(original).where('id', '=', b).execute();
      }
    }
    revision = 'e'.repeat(40);
    await affected(sorted);
    const fresh = await preview();
    assert.notEqual(fresh.configurationHash, plan.configurationHash);
    assert.deepEqual(
      fresh.targets.map((entry) => entry.preview.checkouts[0]!.commitSha),
      [revision, revision],
    );
    const current = confirm(fresh);
    const started = await post(flow + '/run-targets', current);
    assert.equal((await runs()).length, sorted.length);
    const committedCalls = checkout.mock.callCount();
    assert.deepEqual(await post(flow + '/run-targets', current), started);
    assert.equal(checkout.mock.callCount(), committedCalls);
    assert.equal((await runs()).length, sorted.length);
  } finally {
    // The gateway releases its SQLite handle in the preceding teardown hook.
    t.after(() => rm(directory, { recursive: true, force: true }));
    await app.close();
  }
}

test('SQLite batch previews share one Git revision and confirm current target identities before enqueue', (t) =>
  checkBatch(t));
test(
  'PostgreSQL batch previews share one Git revision and confirm current target identities before enqueue',
  { skip: !postgresTestUrl },
  (t) => withIsolatedPostgres(postgresTestUrl!, (url) => checkBatch(t, url)),
);
