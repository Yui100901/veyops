import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import request from 'supertest';
import { flowTarget } from './helpers/flow-target';

test('disabling the model process keeps project creation, monitoring and manual command submission available', async () => {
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
      baseUrl: 'http://127.0.0.1:1',
      model: 'fixture',
      apiKey: 'fixture-only',
    });
    await api.post('/api/v1/ai/providers/' + provider.id + '/test').expect(503);
    const project = await post('/projects', { name: 'Manual delivery', slug: 'manual-delivery' });
    assert.ok(project.id);
    const server = await flowTarget(api);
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
  } finally {
    await app.close();
    await rm(dir, { recursive: true, force: true });
  }
});
