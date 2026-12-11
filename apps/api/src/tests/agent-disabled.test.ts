import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { once } from 'node:events';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import request from 'supertest';
import { flowTarget } from './helpers/flow-target';

test('manual publication, monitoring and command submission work with a disabled or stalled Agent', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-no-agent-'));
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATA_DIR: dir,
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(dir, 'test.db'),
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
    VEYOPS_AI_AGENT_ENABLED: 'false',
  });
  const stalled = createServer((req) => req.resume());
  await new Promise<void>((resolve) => stalled.listen(0, '127.0.0.1', resolve));
  const { createApp } = await import('../bootstrap.js');
  const app = await createApp();
  try {
    await app.init();
    const api = request.agent(app.getHttpServer());
    const post = async (route: string, body: object) =>
      (
        await api
          .post('/api/v1' + route)
          .send(body)
          .expect(201)
      ).body.data;
    await post('/auth/login', { username: 'root', password });
    const newPassword = randomBytes(20).toString('hex');
    await api
      .post('/api/v1/auth/change-password')
      .send({ currentPassword: password, newPassword })
      .expect(200);
    await post('/auth/login', { username: 'root', password: newPassword });
    const provider = await post('/ai/providers', {
      name: 'disabled fixture',
      baseUrl: `http://127.0.0.1:${(stalled.address() as AddressInfo).port}`,
      timeoutSeconds: 10,
      model: 'fixture',
      apiKey: 'fixture-only',
    });
    const testPath = '/api/v1/ai/providers/' + provider.id + '/test';
    const server = await flowTarget(api);
    async function manualOperations(slug: string) {
      const project = await post('/projects', { name: slug, slug });
      const graph = '/projects/' + project.id + '/execution-graph';
      const getGraph = async () => (await api.get('/api/v1' + graph).expect(200)).body.data;
      const initial = await getGraph();
      const canvas = {
        model: 'FLOW_V2',
        nodes: [
          { id: 'start', type: 'START', name: 'Start', start: { execution: { serverId: server } } },
          { id: 'log', type: 'LOG', name: 'Manual release', message: slug },
          { id: 'end', type: 'END', name: 'End' },
        ],
        edges: [
          { from: 'start', to: 'log' },
          { from: 'log', to: 'end' },
        ],
        endpoints: [{ startId: 'start', endId: 'end' }],
        templates: [],
      };
      const saved = (
        await api
          .put('/api/v1' + graph + '/draft')
          .send({ expectedRevision: initial.revision, definition: { canvas } })
          .expect(200)
      ).body.data;
      const published = await post(graph + '/publish', { expectedRevision: saved.revision });
      assert.ok(published.publishedVersion);
      assert.deepEqual((await getGraph()).publishedVersion, published.publishedVersion);
      await api.get('/api/v1/monitoring/servers').expect(200);
      const input = { serverIds: [server] };
      const preview = await post('/commands/preview', input);
      const task = await post('/commands/execute', {
        ...input,
        command: 'true',
        confirmed: true,
        expectedTargetHash: preview.targetHash,
      });
      assert.equal(task.status, 'PENDING');
    }
    await api.post(testPath).expect(503);
    await manualOperations('disabled-release');

    process.env.VEYOPS_AI_AGENT_ENABLED = 'true';
    const received = once(stalled, 'request');
    let finished = false;
    const response = api.post(testPath).then((r) => {
      finished = true;
      return r;
    });
    const first = await Promise.race([
      received.then(() => 'connected'),
      response.then(() => 'finished'),
    ]);
    assert.equal(first, 'connected');
    await manualOperations('stalled-release');
    assert.equal(finished, false, 'manual operations completed while the model was waiting');
    const timeout = await response;
    assert.equal(timeout.status, 502);
    assert.match(JSON.stringify(timeout.body), /超时/);
    assert.ok(!JSON.stringify(timeout.body).includes('fixture-only'));
  } finally {
    stalled.closeAllConnections();
    await new Promise<void>((resolve) => stalled.close(() => resolve()));
    await app.close();
    await rm(dir, { recursive: true, force: true });
  }
});
