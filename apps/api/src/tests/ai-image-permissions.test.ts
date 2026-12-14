import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { AiWireMessage } from '../infrastructure/ai-provider/openai-compatible.service';
import type { SshTarget } from '../infrastructure/ssh/ssh.service';
import { agentToolTurn } from './helpers/agent-tool-model';
import { testGateway } from './helpers/graph-gateway';
import { flowTarget } from './helpers/flow-target';

test('image assistant conversations enforce read, approval, scope and deletion rules through the task API', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-agent-images-'));
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATA_DIR: dir,
    DATABASE_PATH: join(dir, 'test.db'),
    DATABASE_CLIENT: 'sqlite',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    WORKER_ENABLED: 'false',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { OpenAiCompatibleService } =
    await import('../infrastructure/ai-provider/openai-compatible.service.js');
  const { SshService } = await import('../infrastructure/ssh/ssh.service.js');
  const imageId = 'sha256:' + 'a'.repeat(64);
  let tool = '';
  let toolReply = '';
  const reads: string[] = [];
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(OpenAiCompatibleService)
    .useValue({
      complete: async (_connection: unknown, messages: AiWireMessage[]) => {
        const last = messages.at(-1);
        if (last?.role === 'tool') toolReply = last.content ?? '';
        return agentToolTurn(messages, tool);
      },
    })
    .overrideProvider(SshService)
    .useValue({
      withDocker: async (
        server: SshTarget,
        _opts: unknown,
        run: (engine: unknown) => Promise<unknown>,
      ) =>
        run({
          json: async (path: string) => {
            if (path === '/info') return { ID: server.id };
            if (path === '/containers/json?all=1') return [];
            if (path === '/images/' + encodeURIComponent('fixture/app:v1') + '/json')
              return { Id: imageId };
            assert.equal(path, '/images/json?all=1');
            reads.push(server.id);
            return [
              {
                Id: imageId,
                RepoTags: ['fixture/app:v1'],
                RepoDigests: [],
                Size: 1000,
                Created: 1768003200,
              },
            ];
          },
        }),
    })
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    await app.init();
    const api = request.agent(
      await testGateway(t, app, 'agent-policies', process.env.VEYOPS_TEST_PROPOSAL_GATEWAY),
    );
    const root = '/api/v1';
    const post = async (path: string, body: object) =>
      (
        await api
          .post(root + path)
          .send(body)
          .expect(201)
      ).body.data;
    await post('/auth/login', { username: 'root', password });
    const src = await flowTarget(api, true, '192.0.2.1'),
      dest = await flowTarget(api, true, '192.0.2.2'),
      other = await flowTarget(api, false, '192.0.2.3');
    const reg = await post('/registries', {
      name: 'Fixture registry',
      registryUrl: 'registry.example.test',
    });
    await post('/ai/providers', {
      name: 'Fixture AI',
      baseUrl: 'http://127.0.0.1:9999/v1',
      model: 'fixture',
      apiKey: 'fixture-only',
    });
    await api
      .patch(root + '/ai/policies')
      .send({ mode: 'FULL_CONTROL', serverIds: [src, dest] })
      .expect(200);
    const db = app.get(DatabaseService).db;
    const records = () =>
      db.selectFrom('tasks').select(['id', 'task_type', 'payload_json']).execute();
    const session = async (mode: string) =>
      (await post('/ai/conversations', { mode })).id as string;
    async function ask(id: string, name: string, args: object) {
      tool = name;
      toolReply = '';
      const reply = await post('/ai/chat', { conversationId: id, message: JSON.stringify(args) });
      assert.equal(reply.conversationId, id);
      return { reply, result: JSON.parse(toolReply) };
    }
    const migrate = (from: string, to: string) => ({
      operation: 'MIGRATE',
      images: [{ serverId: from, imageId, reference: 'fixture/app:v1' }],
      targetServerIds: [to],
    });
    const pull = { operation: 'PULL', references: ['fixture/app:v1'], targetServerIds: [dest] };
    await t.test(
      'read-only can inspect inventory and Registry without creating proposals or tasks',
      async () => {
        const id = await session('READ_ONLY');
        const listing = await ask(id, 'list_server_images', { serverId: src, keyword: 'fixture' });
        assert.equal(listing.result.items[0].imageId, imageId);
        const registries = await ask(id, 'browse_image_registry', {});
        assert.deepEqual(
          registries.result.find((r: { id: string }) => r.id === reg.id),
          { id: reg.id, name: 'Fixture registry', registryUrl: reg.registryUrl },
        );
        const outside = await ask(id, 'list_server_images', { serverId: other });
        assert.match(outside.result.error, /服务器|范围/);
        assert.deepEqual(reads, [src]);
        const denied = await ask(id, 'manage_image', pull);
        assert.match(denied.result.error, /只读/);
        assert.equal((await records()).length, 0);
        assert.equal(
          (await api.get(root + '/ai/conversations/' + id + '/proposals').expect(200)).body.data
            .length,
          0,
        );
      },
    );
    await t.test(
      'confirmation creates exactly one real image migration task with both authorized endpoints',
      async () => {
        const id = await session('CONFIRM');
        const pending = await ask(id, 'manage_image', migrate(src, dest));
        assert.equal(pending.result.status, 'PENDING_CONFIRMATION', JSON.stringify(pending.result));
        assert.equal((await records()).length, 0);
        await post('/ai/proposals/' + pending.result.proposalId + '/confirm', {});
        const tasks = await records();
        assert.equal(tasks.length, 1);
        assert.equal(tasks[0]!.task_type, 'IMAGE_OPERATION');
        const payload = JSON.parse(tasks[0]!.payload_json);
        assert.equal(payload.imageOperation.operation, 'MIGRATE');
        assert.equal(payload.imageOperation.source.id, src);
        assert.deepEqual(payload.imageOperation.destinationServerIds, [dest]);
        assert.equal(payload.imageOperation.imageId, imageId);
        assert.deepEqual(payload.imageOperation.engineIds, { [src]: src, [dest]: dest });
      },
    );
    await t.test(
      'full control blocks out-of-scope source and destination and reserves deletion for confirmation',
      async () => {
        const id = await session('FULL_CONTROL');
        for (const args of [
          migrate(other, dest),
          migrate(src, other),
          { ...pull, targetServerIds: [other] },
        ]) {
          const denied = await ask(id, 'manage_image', args);
          assert.match(denied.result.error, /授权|范围/);
          assert.deepEqual(denied.reply.proposals, []);
        }
        assert.equal((await records()).length, 1);
        const permitted = await ask(id, 'manage_image', pull);
        assert.equal(permitted.result.status, 'TASK_CREATED');
        const pulled = (await records()).find((r) => r.id === permitted.result.taskId)!;
        assert.equal(pulled.task_type, 'IMAGE_OPERATION');
        assert.equal(JSON.parse(pulled.payload_json).imageOperation.operation, 'PULL');
        const pending = await ask(await session('FULL_CONTROL'), 'manage_image', {
          operation: 'DELETE',
          images: [{ serverId: src, imageId, reference: 'fixture/app:v1' }],
        });
        assert.equal(pending.result.status, 'PENDING_CONFIRMATION', JSON.stringify(pending.result));
        assert.equal((await records()).length, 2);
        await post('/ai/proposals/' + pending.result.proposalId + '/confirm', {});
        const deleted = (await records()).filter(
          (r) => JSON.parse(r.payload_json).imageOperation.operation === 'DELETE',
        );
        assert.equal(deleted.length, 1);
        assert.equal(deleted[0]!.task_type, 'IMAGE_OPERATION');
      },
    );
    await t.test(
      'approval rechecks a narrower server policy after the proposal is displayed',
      async () => {
        const id = await session('CONFIRM');
        const pending = await ask(id, 'manage_image', migrate(src, dest));
        assert.equal(pending.result.status, 'PENDING_CONFIRMATION');
        const path = root + '/ai/conversations/' + id + '/proposals';
        const [visible] = (await api.get(path).expect(200)).body.data;
        assert.equal(visible.id, pending.result.proposalId);
        assert.ok(Object.keys(visible.preview).length > 0);
        assert.ok(Object.keys(visible.payload).length > 0);
        const before = await records();
        await api
          .patch(root + '/ai/policies')
          .send({ mode: 'FULL_CONTROL', serverIds: [src] })
          .expect(200);
        for (const url of [path, root + '/ai/proposals']) {
          const rows = (await api.get(url).expect(200)).body.data as (typeof visible)[];
          const withdrawn = rows.find((row) => row.id === visible.id);
          assert.equal(withdrawn.scopeRevoked, true);
          assert.deepEqual(withdrawn.payload, {});
          assert.deepEqual(withdrawn.preview, {});
          assert.equal(withdrawn.taskId, null);
        }
        await api
          .post(root + '/ai/proposals/' + pending.result.proposalId + '/confirm')
          .send({})
          .expect(403);
        const rejection = await post('/ai/proposals/' + visible.id + '/reject', {});
        assert.equal(rejection.proposal.status, 'REJECTED');
        assert.equal(rejection.proposal.scopeRevoked, true);
        assert.deepEqual(rejection.proposal.preview, {});
        assert.deepEqual(await records(), before);
      },
    );
  } finally {
    await app.close();
    t.after(() => rm(dir, { recursive: true, force: true }));
  }
});
