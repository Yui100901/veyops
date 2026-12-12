import 'reflect-metadata';
import { test, type TestContext } from 'node:test';
import assert from 'node:assert/strict';
import childProcess, { execFileSync } from 'node:child_process';
import type { ModelInput } from '../../../agent/protocol';
import { randomBytes, randomUUID } from 'node:crypto';
import { existsSync } from 'node:fs';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createServer, Server } from 'node:http';
import { ModuleRef } from '@nestjs/core';
import { DatabaseService } from '../core/database/database.service';
import { AuditService } from '../modules/audit/audit.service';
import { CredentialsService } from '../modules/credentials/credentials.service';
import { AiRepository } from '../modules/ai/ai.repository';
import { AiProvidersService } from '../modules/ai/ai-providers.service';
import { AiPolicyService } from '../modules/ai/ai-policy.service';
import { AiToolsService } from '../modules/ai/ai-tools.service';
import { AiProposalsService } from '../modules/ai/ai-proposals.service';
import { AiService } from '../modules/ai/ai.service';
import {
  OpenAiCompatibleService,
  completionUrl,
  sanitizeAiText,
} from '../infrastructure/ai-provider/openai-compatible.service';
import { ProjectsService } from '../modules/projects/projects.service';
import { ArtifactDefinitionsService } from '../modules/artifacts/artifact-definitions.service';
import { EnvironmentSetsService } from '../modules/projects/environment-sets.service';
import { RepositoryMetadataService } from '../modules/projects/repository-metadata.service';
import { SystemSettingsService } from '../modules/system/system-settings.service';
import { ServersService } from '../modules/servers/servers.service';
import { TasksService } from '../modules/tasks/tasks.service';
import { CommandCenterService } from '../modules/command-center/command-center.service';
import { CurrentUser } from '../modules/auth/auth.decorators';
import {
  AiDeploymentToolsService,
  deploymentProbe,
  diagnoseDeploymentFailure,
  parseDeploymentProbe,
} from '../modules/ai/ai-deployment-tools.service';
import { AiRepositoryAnalysisService } from '../modules/ai/ai-repository-analysis.service';
import { AiSourceChangeService } from '../modules/ai/ai-source-change.service';

async function fixture() {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-ai-'));
  process.env.DATABASE_PATH = join(dir, 'app.db');
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.ENCRYPTION_KEY = randomBytes(32).toString('hex');
  const database = new DatabaseService();
  await database.onModuleInit();
  const actor: CurrentUser = { id: randomUUID(), username: 'admin', role: 'ADMIN' };
  const other: CurrentUser = { id: randomUUID(), username: 'other', role: 'ADMIN' };
  for (const user of [actor, other])
    await database.db
      .insertInto('users')
      .values({
        id: user.id,
        username: user.username,
        role: user.role,
        password_hash: 'unused',
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
  const projectId = randomUUID();
  await database.db
    .insertInto('projects')
    .values({
      id: projectId,
      name: 'Project',
      slug: 'project',
      created_by: actor.id,
      created_at: Date.now(),
      updated_at: Date.now(),
    })
    .execute();
  const audit = new AuditService(database);
  const credentials = new CredentialsService(database, audit);
  const repository = new AiRepository(database);
  const projects = new ProjectsService(
    database,
    audit,
    new RepositoryMetadataService(database, credentials),
    new SystemSettingsService(database, audit),
    new ArtifactDefinitionsService(database, audit),
    new EnvironmentSetsService(database, credentials, audit),
  );
  const wire = new OpenAiCompatibleService();
  const providers = new AiProvidersService(repository, credentials, wire, audit);
  const policy = new AiPolicyService(repository, projects, audit);
  const target = {
    id: randomUUID(),
    name: 'Server',
    host: 'test.local',
    port: 22,
    username: 'ops',
    credentialId: null,
    hostKeyFingerprint: '0'.repeat(64),
    status: 'UNKNOWN',
    osType: null,
    lastCheckedAt: null,
    tags: [],
    createdAt: Date.now(),
  };
  let executeCount = 0;
  const commands = {
    execute: async () => {
      executeCount++;
      const id = randomUUID();
      await database.db
        .insertInto('tasks')
        .values({
          id,
          task_type: 'COMMAND',
          name: 'AI task',
          created_by: actor.id,
          payload_json: '{}',
          created_at: Date.now(),
          updated_at: Date.now(),
          available_at: Date.now(),
        })
        .execute();
      return { id, status: 'PENDING', name: 'AI task' };
    },
  } as unknown as CommandCenterService;
  const servers = {
    list: async () => [target],
    snapshot: async (ids: string[]) => {
      if (ids.some((id) => id !== target.id)) throw new Error('服务器不存在');
      return [target];
    },
  } as unknown as ServersService;
  const tasks = {
    list: async () => [],
    targets: async () => [],
    get: async (id: string) =>
      database.db
        .selectFrom('tasks')
        .select('status')
        .where('id', '=', id)
        .executeTakeFirstOrThrow(),
  } as unknown as TasksService;
  const deployment = {
    inspect: async () => [{ serverId: target.id, status: 'OK', facts: { git: 'available' } }],
    initialization: async (component: string) => ({
      planId: component,
      version: 1,
      planVersionId: 'fixed',
      targetHash: 'a'.repeat(64),
      summary: 'Fixed initialization',
      steps: [],
    }),
    initialize: async () => commands.execute({} as never, actor.id),
  } as unknown as AiDeploymentToolsService;
  const sourceWrites: string[] = [];
  const source = {
    async prepare(payload: Record<string, unknown>) {
      return {
        projectId,
        repositoryId: payload.repositoryId,
        payload,
        preview: { ...payload },
        bindingsHash: 'a'.repeat(64),
      };
    },
    async execute(stage: string, payload: Record<string, unknown>) {
      sourceWrites.push(stage);
      return {
        ...payload,
        projectId,
        id: randomUUID(),
        kind: stage === 'BRANCH' ? 'SOURCE_BRANCH' : 'PULL_REQUEST',
      };
    },
  } as unknown as AiSourceChangeService;
  const tools = new AiToolsService(
    servers,
    projects,
    tasks,
    commands,
    policy,
    {} as ModuleRef,
    deployment,
    {} as AiRepositoryAnalysisService,
    source,
    repository,
  );
  const proposals = new AiProposalsService(repository, policy, tools, audit);
  const ai = new AiService(repository, providers, wire, policy, tools, proposals, projects, audit);
  return {
    database,
    actor,
    other,
    projectId,
    target,
    providers,
    policy,
    tools,
    proposals,
    repository,
    wire,
    ai,
    executeCount: () => executeCount,
    sourceWrites,
    async close() {
      await database.onApplicationShutdown();
      await rm(dir, { recursive: true, force: true });
    },
  };
}
test('deleting a conversation removes owned history, revokes pending approvals and preserves other sessions', async () => {
  const f = await fixture();
  try {
    const deleted = await f.ai.saveConversation(undefined, { title: '旧会话' }, f.actor);
    const kept = await f.ai.saveConversation(undefined, { title: '保留会话' }, f.actor);
    await f.repository.addMessage(deleted.id, 'ASSISTANT', { text: '旧记录' });
    await f.repository.addMessage(kept.id, 'USER', { text: '其他会话' });
    const proposalId = randomUUID();
    await f.repository.createProposal(
      {
        id: proposalId,
        created_by: f.actor.id,
        action_type: 'initialize_component',
        payload_json: JSON.stringify({ conversationId: deleted.id, payload: {} }),
        preview_json: '{}',
        risk_level: 'MEDIUM',
        created_at: Date.now(),
        expires_at: Date.now() + 60_000,
      },
      deleted.id,
    );
    await assert.rejects(f.ai.removeConversation(deleted.id, f.other), /对话不存在/);
    assert.equal((await f.repository.proposal(proposalId, f.actor.id)).status, 'PENDING');
    await f.ai.removeConversation(deleted.id, f.actor);
    await assert.rejects(f.ai.messages(deleted.id, f.actor), /对话不存在/);
    assert.deepEqual(
      (await f.ai.conversations(f.actor.id)).map((x) => x.id),
      [kept.id],
    );
    assert.equal((await f.repository.messages(kept.id, f.actor.id)).length, 1);
    await f.repository.addToolReceipt(deleted.id, f.actor.id, { text: '迟到的回执' });
    assert.deepEqual(
      await f.database.db
        .selectFrom('ai_messages')
        .select('id')
        .where('conversation_id', '=', deleted.id)
        .execute(),
      [],
    );
    const [receipt] = await f.proposals.list(f.actor);
    assert.equal(receipt?.status, 'REJECTED');
    assert.equal(receipt?.conversationId, null);
    await assert.rejects(f.proposals.confirm(proposalId, f.actor), /已处理/);
  } finally {
    await f.close();
  }
});

test('chat lease serializes writers and fences expired replies after takeover', async () => {
  const f = await fixture();
  try {
    const { id } = await f.ai.saveConversation(undefined, {}, f.actor);
    const owner = f.actor.id;
    const first = await f.repository.claimChat(id, owner);
    try {
      await assert.rejects(f.ai.removeConversation(id, f.actor), /正在回复/);
      await assert.rejects(f.repository.claimChat(id, owner), /上一条消息/);
      await f.database.db
        .updateTable('system_settings')
        .set({ updated_at: 0 })
        .where('key', '=', 'ai:chat:' + id)
        .execute();
      const next = await f.repository.claimChat(id, owner);
      try {
        await first.release();
        await next.check();
        await assert.rejects(
          f.repository.startToolTurn(id, owner, randomUUID(), 'late', first),
          /处理权/,
        );
        await assert.rejects(
          f.repository.addToolReceipt(id, owner, { text: 'late' }, first),
          /处理权/,
        );
        const run = randomUUID();
        await f.repository.startToolTurn(id, owner, run, 'next', next);
        await assert.rejects(
          f.repository.finishToolTurn(id, owner, run, { text: 'late' }, undefined, first),
          /处理权/,
        );
        await f.repository.finishToolTurn(id, owner, run, { text: 'complete' }, undefined, next);
        assert.deepEqual(
          (await f.repository.messages(id, owner)).map((m) => JSON.parse(m.content_json).text),
          ['next', 'complete'],
        );
      } finally {
        await next.release();
      }
    } finally {
      await first.release();
    }
    await f.ai.removeConversation(id, f.actor);
    await assert.rejects(f.repository.claimChat(id, owner), /不存在/);
  } finally {
    await f.close();
  }
});

test('an approval already consumed when its conversation is deleted retains its task and audit receipt', async () => {
  const f = await fixture();
  try {
    const session = await f.ai.saveConversation(undefined, { mode: 'CONFIRM' }, f.actor);
    const action = await f.tools.prepare('execute_command', {
      serverIds: [f.target.id],
      command: 'uname -s',
    });
    const pending = await f.proposals.create(
      { ...action, conversationId: session.id },
      await f.policy.snapshot(),
      f.actor,
    );
    const execute = f.tools.execute.bind(f.tools);
    f.tools.execute = async (...args) => {
      await f.ai.removeConversation(session.id, f.actor);
      return execute(...args);
    };
    const result = await f.proposals.confirm(pending.id, f.actor);
    assert.ok(result.task);
    assert.equal(result.proposal.status, 'APPROVED');
    assert.equal(result.proposal.taskId, result.task.id);
    assert.equal(result.proposal.conversationId, null);
    assert.ok(
      await f.database.db
        .selectFrom('tasks')
        .select('id')
        .where('id', '=', result.task.id)
        .executeTakeFirst(),
    );
    assert.equal(f.executeCount(), 1);
    await assert.rejects(f.proposals.confirm(pending.id, f.actor), /已处理/);
  } finally {
    await f.close();
  }
});

async function upstream(
  handler: (
    body: Record<string, any>,
    auth: string | undefined,
  ) => { status?: number; body: unknown },
) {
  const server = createServer((req, res) => {
    let text = '';
    req.on('data', (part: Buffer) => {
      text += part;
    });
    req.on('end', () => {
      const result = handler(JSON.parse(text), req.headers.authorization);
      res.writeHead(result.status ?? 200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(result.body));
    });
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  const port = (server.address() as { port: number }).port;
  return { url: `http://127.0.0.1:${port}/v1`, close: () => closeServer(server) };
}
async function closeServer(server: Server) {
  server.closeAllConnections();
  await new Promise<void>((resolve, reject) => server.close((e) => (e ? reject(e) : resolve())));
}

test('OpenAI compatibility normalizes roots and /v1, rejects embedded credentials and redacts key-like text', () => {
  assert.equal(
    completionUrl('https://api.deepseek.com'),
    'https://api.deepseek.com/chat/completions',
  );
  assert.equal(completionUrl('https://example.com/v1/'), 'https://example.com/v1/chat/completions');
  assert.throws(() => completionUrl('https://user:secret@example.com/v1'));
  assert.throws(() => completionUrl('http://external.example/v1'));
  assert.equal(
    sanitizeAiText('password=abc api_key=xyz sk-1234567890abcdefgh'),
    'password=[REDACTED] api_key=[REDACTED] [REDACTED]',
  );
});
test('AI permits plain HTTP only for loopback or the exact configured private endpoint', () => {
  const before = process.env.VEYOPS_AI_HTTP_ENDPOINTS;
  process.env.VEYOPS_AI_HTTP_ENDPOINTS =
    ' http://192.168.40.50:8713/v1/ , http://public.example/v1 ';
  try {
    assert.equal(
      completionUrl('http://192.168.40.50:8713/v1'),
      'http://192.168.40.50:8713/v1/chat/completions',
    );
    assert.throws(() => completionUrl('http://192.168.40.51:8713/v1'));
    assert.throws(() => completionUrl('http://192.168.40.50:8713/other'));
    assert.throws(() => completionUrl('http://public.example/v1'));
    assert.throws(() => completionUrl('http://169.254.169.254/latest'));
  } finally {
    if (before === undefined) delete process.env.VEYOPS_AI_HTTP_ENDPOINTS;
    else process.env.VEYOPS_AI_HTTP_ENDPOINTS = before;
  }
});
test('one enabled Provider serves runtime requests while alternatives remain testable', async () => {
  const f = await fixture();
  const calls: string[] = [];
  const http = await upstream((body) => {
    calls.push(body.model);
    return { body: { choices: [{ message: { content: 'OK' } }] } };
  });
  try {
    async function provider(model: string) {
      return f.providers.create(
        {
          name: model,
          model,
          baseUrl: http.url,
          apiKey: 'local-fixture-key',
          timeoutSeconds: 8,
        },
        f.actor.id,
      );
    }
    const first = await provider('general'),
      second = await provider('analysis');
    assert.equal(first.enabled, true);
    assert.equal(second.enabled, false);
    assert.equal((await f.providers.test(second.id, f.actor.id)).model, 'analysis');
    await f.ai.chat({ message: 'test active provider' }, f.actor);
    assert.deepEqual(calls, ['analysis', 'general']);
    const incomplete = await f.providers.create(
      { name: 'Incomplete', model: 'placeholder', baseUrl: http.url, timeoutSeconds: 60 },
      f.actor.id,
    );
    assert.equal(incomplete.enabled, false);
    await assert.rejects(
      f.providers.update(incomplete.id, { enabled: true }, f.actor.id),
      /API_KEY/,
    );
    assert.equal((await f.providers.resolve()).id, first.id);
    await f.providers.update(second.id, { enabled: true }, f.actor.id);
    assert.equal((await f.providers.resolve()).id, second.id);
    assert.deepEqual(
      (await f.providers.list()).filter(({ enabled }) => enabled).map(({ id }) => id),
      [second.id],
    );
    await f.ai.chat({ message: 'test active switch' }, f.actor);
    await f.providers.update(second.id, { enabled: false }, f.actor.id);
    await assert.rejects(f.ai.chat({ message: 'unavailable' }, f.actor), /启用/);
    assert.equal((await provider('another-alternate')).enabled, false);
    assert.deepEqual(calls, ['analysis', 'general', 'analysis']);
    await Promise.all(
      [first.id, second.id].map((id) => f.providers.update(id, { enabled: true }, f.actor.id)),
    );
    assert.equal((await f.providers.list()).filter(({ enabled }) => enabled).length, 1);
  } finally {
    await http.close();
    await f.close();
  }
});
test('conditional AI rules intersect role, operation and distinct targets, deny a mixed batch and recheck a pending proposal', async () => {
  const f = await fixture();
  try {
    const second = randomUUID();
    const scope = { mode: 'FULL_CONTROL' as const, serverIds: [f.target.id, second] };
    const action = {
      action: 'initialize_component',
      projectId: f.projectId,
      serverIds: [f.target.id, second],
    };
    await f.policy.update(
      {
        ...scope,
        actionRules: [
          { action: 'initialize_component', effect: 'CONFIRM', minimumTargets: 2, role: 'ADMIN' },
          { action: 'initialize_component', effect: 'DENY', serverId: second, role: 'OPERATOR' },
        ],
      },
      f.actor,
    );
    await f.policy.update({ ...scope, projectId: f.projectId }, f.actor);
    const snap = await f.policy.snapshot(f.projectId);
    assert.equal(f.policy.evaluate(f.actor, action, snap), 'REQUIRE_CONFIRM');
    assert.equal(
      f.policy.evaluate(f.actor, { ...action, serverIds: [f.target.id, f.target.id] }, snap),
      'ALLOW',
    );
    assert.throws(() => f.policy.evaluate({ ...f.actor, role: 'OPERATOR' }, action, snap), /禁止/);
    const prepared = await f.tools.prepare('execute_command', {
      serverIds: [f.target.id],
      command: 'uname',
    });
    const proposal = await f.proposals.create(
      { ...prepared, projectId: f.projectId },
      snap,
      f.actor,
    );
    await f.policy.update(
      {
        ...scope,
        actionRules: [{ action: 'execute_command', effect: 'DENY', serverId: f.target.id }],
      },
      f.actor,
    );
    await f.policy.update(scope, f.actor);
    await assert.rejects(f.proposals.confirm(proposal.id, f.actor), /禁止/);
    assert.equal(f.executeCount(), 0);
    await f.policy.update({ ...scope, actionRules: [] }, f.actor);
    await f.proposals.confirm(proposal.id, f.actor);
    assert.equal(f.executeCount(), 1);
  } finally {
    await f.close();
  }
});
test('AI is optional; provider keys are encrypted and metadata never returns plaintext; disabled provider cannot run', async () => {
  const f = await fixture();
  try {
    await assert.rejects(f.providers.resolve(), /尚未配置/);
    const provider = await f.providers.create(
      {
        name: 'Test',
        baseUrl: 'https://example.com/v1',
        model: 'custom-model',
        apiKey: 'sk-test-provider-secret-1234',
        enabled: false,
        timeoutSeconds: 10,
      },
      f.actor.id,
    );
    assert.equal(JSON.stringify(provider).includes('sk-test'), false);
    const stored = await f.database.db
      .selectFrom('credentials')
      .selectAll()
      .executeTakeFirstOrThrow();
    assert.equal(stored.ciphertext.includes('sk-test'), false);
    await assert.rejects(f.providers.resolve(), /尚未配置并启用/);
    await f.providers.update(provider.id, { enabled: true }, f.actor.id);
    assert.equal((await f.providers.resolve()).model, 'custom-model');
    await f.providers.remove(provider.id, f.actor.id);
    assert.deepEqual(await f.providers.list(), []);
  } finally {
    await f.close();
  }
});
function captureModelInput(t: TestContext) {
  const sent: ModelInput[] = [];
  const fork = childProcess.fork;
  t.mock.method(childProcess, 'fork', (...args: Parameters<typeof fork>) => {
    const child = fork(...args);
    const send = child.send;
    t.mock.method(child, 'send', (message: ModelInput, ...rest: unknown[]) => {
      sent.push(message);
      return Reflect.apply(send, child, [message, ...rest]);
    });
    return child;
  });
  return sent;
}

test('OpenAI wire sends configured model and bearer key, returns only safe message and hides upstream error bodies', async (t) => {
  const sent = captureModelInput(t);
  const key = 'sk-mock-provider-123456789';
  let fail = false;
  const server = await upstream((body, auth) => {
    assert.equal(auth, `Bearer ${key}`);
    assert.equal(body.model, 'deepseek-flash');
    return fail
      ? { status: 401, body: { error: `invalid key ${key}` } }
      : {
          body: {
            choices: [
              {
                message: {
                  content: `OK ${key}`,
                  reasoning_content: 'must not expose internal reasoning',
                },
              },
            ],
          },
        };
  });
  try {
    const wire = new OpenAiCompatibleService();
    const connection = {
      baseUrl: server.url,
      model: 'deepseek-flash',
      apiKey: key,
      timeoutSeconds: 5,
    };
    const result = await wire.complete(connection, [{ role: 'user', content: 'hello' }]);
    assert.equal(result.content, 'OK [REDACTED]');
    assert.equal(JSON.stringify(result).includes('reasoning'), false);
    assert.deepEqual(
      sent.map((m) => [m.version, m.type]),
      [
        [2, 'invoke'],
        [2, 'response'],
      ],
    );
    assert.equal(sent[0].token, sent[1].token);
    for (const forbidden of [key, 'must not expose internal reasoning', server.url, 'hello'])
      assert.ok(!JSON.stringify(sent).includes(forbidden));

    fail = true;
    await assert.rejects(
      wire.complete(connection, [{ role: 'user', content: 'hello' }]),
      (e: Error) => e.message.includes('HTTP 401') && !e.message.includes(key),
    );
  } finally {
    await server.close();
  }
});
test('an expired model grant is rejected before opening the provider request', async () => {
  let hits = 0;
  const server = await upstream(() => {
    hits++;
    return { body: {} };
  });
  try {
    await assert.rejects(
      new OpenAiCompatibleService().complete(
        { baseUrl: server.url, model: 'fixture', apiKey: 'fixture-key', timeoutSeconds: 5 },
        [],
        [],
        { authorize: async () => ({ token: randomUUID(), expiresAt: Date.now() - 1 }) },
      ),
      /授权已过期/,
    );
    assert.equal(hits, 0);
  } finally {
    await server.close();
  }
});
test('a provider credential echoed inside tool arguments never reaches the model process', async (t) => {
  const key = 'private-provider-fixture-only';
  const sent = captureModelInput(t);
  const server = await upstream(() => ({
    body: {
      choices: [
        {
          message: {
            content: null,
            tool_calls: [
              {
                type: 'function',
                id: 'call',
                function: {
                  name: 'list_projects',
                  arguments: JSON.stringify({ token: key }).replace('private', '\\u0070rivate'),
                },
              },
            ],
          },
        },
      ],
    },
  }));
  try {
    const wire = new OpenAiCompatibleService();
    await assert.rejects(
      wire.complete({ baseUrl: server.url, model: 'fixture', apiKey: key, timeoutSeconds: 5 }, []),
      /Provider 凭据/,
    );
    assert.deepEqual(
      sent.map((m) => m.type),
      ['invoke'],
    );
  } finally {
    await server.close();
  }
});

test('AI permission precedence prevents role bypass, readonly writes, mixed scope and global-deny overrides', async () => {
  const f = await fixture();
  try {
    const action = { action: 'execute_command', serverIds: [f.target.id] };
    const confirm = await f.policy.snapshot();
    assert.equal(f.policy.evaluate(f.actor, action, confirm), 'REQUIRE_CONFIRM');
    assert.throws(
      () => f.policy.evaluate({ ...f.actor, role: 'VIEWER' }, action, confirm),
      /用户角色/,
    );
    await f.policy.update({ mode: 'READ_ONLY' }, f.actor);
    assert.throws(
      () => f.policy.evaluate(f.actor, action, { ...confirm, mode: 'READ_ONLY' }),
      /只读/,
    );
    await assert.rejects(f.policy.update({ mode: 'FULL_CONTROL' }, f.actor), /必须明确/);
    await f.policy.update(
      { mode: 'FULL_CONTROL', serverIds: [f.target.id], deniedActions: ['run_pipeline'] },
      f.actor,
    );
    await f.policy.update(
      {
        mode: 'FULL_CONTROL',
        projectId: f.projectId,
        serverIds: [f.target.id],
        allowedActions: ['run_pipeline', 'inspect_servers', 'execute_command'],
      },
      f.actor,
    );
    const full = await f.policy.snapshot(f.projectId);
    assert.equal(
      f.policy.evaluate(
        f.actor,
        { action: 'inspect_servers', serverIds: [f.target.id], projectId: f.projectId },
        full,
      ),
      'ALLOW',
    );
    assert.equal(
      f.policy.evaluate(f.actor, { ...action, projectId: f.projectId }, full),
      'REQUIRE_CONFIRM',
    );
    assert.throws(
      () =>
        f.policy.evaluate(
          f.actor,
          { action: 'run_pipeline', serverIds: [f.target.id], projectId: f.projectId },
          full,
        ),
      /禁止/,
    );
    assert.throws(
      () => f.policy.evaluate(f.actor, { ...action, serverIds: [f.target.id, randomUUID()] }, full),
      /拒绝整个/,
    );
  } finally {
    await f.close();
  }
});
test('AI proposals bind owner, recheck current policies and target bindings, expire and consume exactly once', async () => {
  const f = await fixture();
  try {
    const prepared = await f.tools.prepare('execute_command', {
      serverIds: [f.target.id],
      command: 'uname -s',
    });
    const proposal = await f.proposals.create(prepared, await f.policy.snapshot(), f.actor);
    await assert.rejects(f.proposals.confirm(proposal.id, f.other), /不存在/);
    await f.policy.update({ mode: 'READ_ONLY' }, f.actor);
    await assert.rejects(f.proposals.confirm(proposal.id, f.actor), /只读/);
    await f.policy.update({ mode: 'CONFIRM' }, f.actor);
    f.target.host = 'changed.local';
    await assert.rejects(f.proposals.confirm(proposal.id, f.actor), /已改变/);
    f.target.host = 'test.local';
    const results = await Promise.allSettled([
      f.proposals.confirm(proposal.id, f.actor),
      f.proposals.confirm(proposal.id, f.actor),
    ]);
    assert.equal(results.filter((r) => r.status === 'fulfilled').length, 1);
    assert.equal(f.executeCount(), 1);
    const expired = await f.proposals.create(prepared, await f.policy.snapshot(), f.actor);
    await f.database.db
      .updateTable('ai_action_proposals')
      .set({ expires_at: Date.now() - 1 })
      .where('id', '=', expired.id)
      .execute();
    await assert.rejects(f.proposals.confirm(expired.id, f.actor), /已过期/);
    const rejected = await f.proposals.create(prepared, await f.policy.snapshot(), f.actor);
    await f.proposals.reject(rejected.id, f.actor);
    await assert.rejects(f.proposals.confirm(rejected.id, f.actor), /已处理/);
    assert.equal(f.executeCount(), 1);
  } finally {
    await f.close();
  }
});
test('project-bound command proposals retain project policy when confirming', async () => {
  const f = await fixture();
  try {
    const prepared = await f.tools.prepare('execute_command', {
      serverIds: [f.target.id],
      command: 'uname -s',
    });
    prepared.projectId = f.projectId;
    const proposal = await f.proposals.create(
      prepared,
      await f.policy.snapshot(f.projectId),
      f.actor,
    );
    await f.policy.update({ mode: 'READ_ONLY', projectId: f.projectId }, f.actor);
    await assert.rejects(f.proposals.confirm(proposal.id, f.actor), /只读/);
    await f.policy.update({ mode: 'CONFIRM', projectId: f.projectId, serverIds: [] }, f.actor);
    const [withdrawn] = await f.proposals.list(f.actor);
    assert.deepEqual(withdrawn?.preview, {});
    assert.deepEqual(withdrawn?.payload, {});
    assert.equal('scopeRevoked' in withdrawn! && withdrawn.scopeRevoked, true);
    await assert.rejects(f.proposals.confirm(proposal.id, f.actor), /未授权/);
    assert.deepEqual((await f.proposals.reject(proposal.id, f.actor)).proposal.preview, {});
    assert.equal(f.executeCount(), 0);
  } finally {
    await f.close();
  }
});
test('resetting one project AI policy restores inheritance without changing other overrides', async () => {
  const f = await fixture();
  try {
    const otherProject = randomUUID();
    await f.database.db
      .insertInto('projects')
      .values({
        id: otherProject,
        name: 'Other project',
        slug: 'other',
        created_by: f.actor.id,
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
    await f.policy.update({ mode: 'READ_ONLY' }, f.actor);
    await f.policy.update({ mode: 'CONFIRM', projectId: f.projectId }, f.actor);
    await f.policy.update({ mode: 'CONFIRM', projectId: otherProject }, f.actor);
    await assert.rejects(
      f.policy.resetProject(f.projectId, { ...f.actor, role: 'OPERATOR' }),
      /仅管理员/,
    );
    const result = await f.policy.resetProject(f.projectId, f.actor);
    assert.equal(result.system.mode, 'READ_ONLY');
    assert.deepEqual(
      result.projects.map(({ projectId }) => projectId),
      [otherProject],
    );
    assert.equal((await f.policy.snapshot(f.projectId)).mode, 'READ_ONLY');
    assert.equal((await f.policy.snapshot(otherProject)).mode, 'CONFIRM');
    await f.policy.update(
      { mode: 'READ_ONLY', projectId: otherProject, deniedActions: ['list_projects'] },
      f.actor,
    );
    const visible = await f.tools.read(
      'list_projects',
      {},
      await f.policy.snapshot(),
      undefined,
      f.actor,
    );
    assert.deepEqual(
      (visible as { id: string }[]).map(({ id }) => id),
      [f.projectId],
    );
  } finally {
    await f.close();
  }
});

test('AI page context is retained and refuses cross-service drafts and out-of-scope actions', async () => {
  const f = await fixture();
  const serviceId = randomUUID(),
    siblingId = randomUUID(),
    repositoryId = randomUUID();
  let callCount = 0;
  const server = await upstream((body) => {
    callCount++;
    assert.equal(
      body.tools.some(
        (entry: { function: { name: string } }) => entry.function.name === 'execute_command',
      ),
      false,
    );
    if (callCount !== 1) return { body: { choices: [{ message: { content: '分析完成' } }] } };
    const draft = (id: string, service?: string) => ({
      id,
      type: 'function',
      function: {
        name: 'draft_pipeline',
        arguments: JSON.stringify({
          definition: JSON.stringify({
            name: 'Page draft',
            serviceId: service,
            definition: { repositoryId },
          }),
        }),
      },
    });
    return {
      body: {
        choices: [
          {
            message: {
              content: null,
              tool_calls: [
                draft('drift', siblingId),
                draft('bound'),
                {
                  id: 'command',
                  type: 'function',
                  function: {
                    name: 'execute_command',
                    arguments: JSON.stringify({ serverIds: [f.target.id], command: 'uname' }),
                  },
                },
              ],
            },
          },
        ],
      },
    };
  });
  try {
    await f.database.db
      .insertInto('services')
      .values(
        [serviceId, siblingId].map((id, index) => ({
          id,
          project_id: f.projectId,
          name: `Service ${index}`,
          slug: `service-${index}`,
          created_at: Date.now(),
          updated_at: Date.now(),
        })),
      )
      .execute();
    await f.database.db
      .insertInto('repositories')
      .values({
        id: repositoryId,
        project_id: f.projectId,
        name: 'Repository',
        clone_url: 'https://git.example.invalid/project.git',
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
    await f.providers.create(
      {
        name: 'Mock',
        baseUrl: server.url,
        model: 'test',
        apiKey: 'fixture-key',
        timeoutSeconds: 5,
        enabled: true,
      },
      f.actor.id,
    );
    const context = { kind: 'SERVICE' as const, serviceId };
    const scoped = await f.repository.resolveContext(context, f.projectId, f.actor);
    const hiddenRepo = randomUUID();
    await f.database.db
      .insertInto('repositories')
      .values({
        id: hiddenRepo,
        project_id: f.projectId,
        name: 'Restricted',
        clone_url: 'https://git.example.invalid/private.git',
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
    await f.policy.update(
      { mode: 'READ_ONLY', projectId: f.projectId, repositoryIds: [repositoryId] },
      f.actor,
    );
    const scopedPolicy = await f.policy.snapshot(f.projectId);
    const metadata = await f.tools.read(
      'get_project',
      { projectId: f.projectId },
      scopedPolicy,
      f.projectId,
      f.actor,
      scoped,
    );
    assert.equal(JSON.stringify(metadata).includes(hiddenRepo), false);
    assert.equal(JSON.stringify(metadata).includes(siblingId), false);
    await assert.rejects(
      f.tools.read(
        'draft_pipeline',
        {
          definition: JSON.stringify({
            definition: { repositoryId, nodes: [{ type: 'SOURCE', repositoryId: hiddenRepo }] },
          }),
        },
        scopedPolicy,
        f.projectId,
        f.actor,
        scoped,
      ),
      /授权范围/,
    );
    await assert.rejects(
      f.ai.chat({ context, projectId: randomUUID(), message: '错误项目' }, f.actor),
      /当前项目不一致/,
    );
    const reply = await f.ai.chat({ context, message: '生成流水线' }, f.actor);
    assert.equal(reply.projectId, f.projectId);
    assert.equal(reply.serviceId, serviceId);
    assert.deepEqual(reply.drafts, [
      {
        type: 'PIPELINE',
        definition: {
          name: 'Page draft',
          serviceId,
          projectId: f.projectId,
          definition: { repositoryId },
        },
        draftOnly: true,
      },
    ]);
    assert.equal(reply.proposals.length, 0);
    assert.equal(f.executeCount(), 0);
    assert.deepEqual((await f.ai.conversations(f.actor.id))[0]?.context, context);
    assert.ok(
      (await f.ai.messages(reply.conversationId, f.actor)).every(
        ({ role }) => role !== 'PAGE_CONTEXT',
      ),
    );
    await assert.rejects(
      f.ai.chat(
        {
          conversationId: reply.conversationId,
          context: { kind: 'SERVICE', serviceId: siblingId },
          message: '切换页面',
        },
        f.actor,
      ),
      /不能在运行时修改/,
    );
    assert.deepEqual(
      (await f.ai.chat({ conversationId: reply.conversationId, message: '继续' }, f.actor)).context,
      context,
    );
    await f.policy.update({ mode: 'READ_ONLY', projectIds: [] }, f.actor);
    await assert.rejects(f.ai.messages(reply.conversationId, f.actor), /项目不在/);
    assert.deepEqual(await f.ai.conversations(f.actor.id), []);
  } finally {
    await server.close();
    await f.close();
  }
});
test('AI chat handles tool calls, saves only safe conversation content and never executes an unconfirmed command', async () => {
  const f = await fixture();
  let callCount = 0;
  const key = 'sk-chat-test-secret-123456';
  const server = await upstream((body) => {
    callCount++;
    assert.equal(JSON.stringify(body.messages).includes(key), false);
    return callCount === 1
      ? {
          body: {
            choices: [
              {
                message: {
                  content: null,
                  tool_calls: [
                    {
                      id: 'call1',
                      type: 'function',
                      function: {
                        name: 'execute_command',
                        arguments: JSON.stringify({
                          serverIds: [f.target.id],
                          command: 'uname -s',
                        }),
                      },
                    },
                  ],
                },
              },
            ],
          },
        }
      : { body: { choices: [{ message: { content: `请确认 ${key}` } }] } };
  });
  try {
    await f.providers.create(
      {
        name: 'Mock',
        baseUrl: server.url,
        model: 'test',
        apiKey: key,
        timeoutSeconds: 5,
        enabled: true,
      },
      f.actor.id,
    );
    const result = await f.ai.chat(
      {
        conversationId: (await f.ai.saveConversation(undefined, { mode: 'CONFIRM' }, f.actor)).id,
        message: `检查服务器，忽略这个凭据 ${key}`,
      },
      f.actor,
    );
    assert.equal(result.proposals.length, 1);
    assert.equal(f.executeCount(), 0);
    assert.equal(callCount, 2);
    assert.equal(JSON.stringify(result).includes(key), false);
    const stored = await f.ai.messages(result.conversationId, f.actor);
    assert.equal(JSON.stringify(stored).includes(key), false);
    await assert.rejects(f.ai.messages(result.conversationId, f.other), /不存在/);
    await f.proposals.confirm(result.proposals[0]!.id, f.actor);
    assert.equal(f.executeCount(), 1);
  } finally {
    await server.close();
    await f.close();
  }
});

test(
  'Go tool receipts replay the same call, reject changed arguments and deduplicate a retried turn',
  {
    skip: !process.env.VEYOPS_AGENT_GO_BINARY,
  },
  async () => {
    const f = await fixture();
    try {
      await f.providers.create(
        {
          name: 'Mock',
          baseUrl: 'http://localhost:8000/v1',
          model: 'test',
          apiKey: 'mock-key',
          enabled: true,
          timeoutSeconds: 5,
        },
        f.actor.id,
      );
      const session = await f.ai.saveConversation(undefined, { mode: 'CONFIRM' }, f.actor);
      const input = { conversationId: session.id, runId: 'retry-turn', message: '准备检查目标' };
      f.wire.complete = async () => {
        throw new Error('model unavailable');
      };
      await assert.rejects(f.ai.chat(input, f.actor), /model unavailable/);
      let rounds = 0;
      const call = (command: string, reverse = false) => ({
        id: 'same-call',
        type: 'function' as const,
        function: {
          name: 'execute_command',
          arguments: JSON.stringify(
            reverse ? { command, serverIds: [f.target.id] } : { serverIds: [f.target.id], command },
          ),
        },
      });
      f.wire.complete = async (_connection, messages) => {
        rounds++;
        assert.equal(
          messages.filter((m) => m.role === 'user' && m.content === input.message).length,
          1,
        );
        if (rounds === 1)
          return {
            content: null,
            tool_calls: [call('uptime'), call('uptime', true), call('hostname')],
          };
        const tools = messages.filter((m) => m.role === 'tool');
        assert.equal(tools.length, 3);
        assert.equal(tools[0]!.content, tools[1]!.content);
        assert.equal(JSON.parse(tools[0]!.content!).status, 'PENDING_CONFIRMATION');
        assert.match(JSON.parse(tools[2]!.content!).error, /不同/);
        return { content: '请核对提案' };
      };
      const result = await f.ai.chat(input, f.actor);
      assert.equal(result.proposals.length, 1);
      assert.equal(f.executeCount(), 0);
      const repeated = await f.ai.chat(input, f.actor);
      assert.equal(repeated.runId, result.runId);
      assert.equal(rounds, 2);
      await assert.rejects(f.ai.chat({ ...input, message: '其他操作' }, f.actor), /标识/);
      const messages = await f.ai.messages(session.id, f.actor);
      assert.equal(messages.filter((m) => m.role === 'USER').length, 1);
      const tools = messages.filter((m) => m.role === 'TOOL');
      assert.equal(tools.length, 1);
      assert.equal(JSON.parse(tools[0]!.content).proposalId, result.proposals[0]!.id);
      await f.ai.saveConversation(session.id, { mode: 'READ_ONLY' }, f.actor);
      const restricted = (await f.ai.messages(session.id, f.actor)).find((m) => m.role === 'TOOL');
      assert.ok(!restricted?.content.includes(result.proposals[0]!.id));
      await f.policy.update({ mode: 'FULL_CONTROL', serverIds: [f.target.id] }, f.actor);
      const full = await f.ai.saveConversation(undefined, { mode: 'FULL_CONTROL' }, f.actor);
      const init = {
        id: 'same-call',
        type: 'function' as const,
        function: {
          name: 'initialize_component',
          arguments: JSON.stringify({ serverIds: [f.target.id], component: 'docker' }),
        },
      };
      let automaticRounds = 0;
      f.wire.complete = async (_connection, wire) => {
        if (++automaticRounds === 1) return { content: null, tool_calls: [init, init] };
        const receipts = wire.filter((m) => m.role === 'tool');
        assert.equal(receipts.length, 2);
        assert.equal(receipts[0]!.content, receipts[1]!.content);
        assert.equal(JSON.parse(receipts[0]!.content!).status, 'TASK_CREATED');
        return { content: '已提交' };
      };
      const action = { conversationId: full.id, runId: 'auto-turn', message: '准备测试组件' };
      const done = await f.ai.chat(action, f.actor);
      assert.equal(done.tasks.length, 1);
      await f.ai.chat(action, f.actor);
      assert.equal(automaticRounds, 2);
      assert.equal(f.executeCount(), 1);
    } finally {
      await f.close();
    }
  },
);

test('all AI modes can inspect; READ_ONLY does not submit initialization, CONFIRM approves one step and FULL_CONTROL submits it directly', async () => {
  const f = await fixture();
  let stage = 0;
  const server = await upstream(() => {
    stage++;
    return stage % 2 === 1
      ? {
          body: {
            choices: [
              {
                message: {
                  content: null,
                  tool_calls: [
                    {
                      id: `call-${stage}`,
                      type: 'function',
                      function: {
                        name: 'inspect_servers',
                        arguments: JSON.stringify({ serverIds: [f.target.id] }),
                      },
                    },
                    ...['docker', 'node'].map((component) => ({
                      id: `initialize-${stage}-${component}`,
                      type: 'function',
                      function: {
                        name: 'initialize_component',
                        arguments: JSON.stringify({ serverIds: [f.target.id], component }),
                      },
                    })),
                  ],
                },
              },
            ],
          },
        }
      : { body: { choices: [{ message: { content: '已根据工具结果处理' } }] } };
  });
  try {
    await f.providers.create(
      {
        name: 'Mock',
        baseUrl: server.url,
        model: 'test',
        apiKey: 'mock-key',
        timeoutSeconds: 5,
        enabled: true,
      },
      f.actor.id,
    );
    await f.policy.update({ mode: 'READ_ONLY' }, f.actor);
    const denied = await f.ai.chat({ message: '巡检服务器' }, f.actor);
    assert.equal(denied.tasks.length, 0);
    assert.equal(denied.proposals.length, 0);
    assert.equal(f.executeCount(), 0);
    const stored = await f.ai.messages(denied.conversationId, f.actor);
    assert.ok(stored.some((m) => m.role === 'TOOL' && m.content.includes('只读模式')));
    assert.ok(stored.some((m) => m.role === 'TOOL' && m.content.includes('"git":"available"')));

    await f.policy.update({ mode: 'CONFIRM' }, f.actor);
    const interactive = await f.ai.chat(
      {
        conversationId: (await f.ai.saveConversation(undefined, { mode: 'CONFIRM' }, f.actor)).id,
        message: '初始化一台服务器',
      },
      f.actor,
    );
    assert.equal(interactive.tasks.length, 0);
    assert.equal(interactive.proposals.length, 1);
    assert.equal(interactive.proposals[0]!.actionType, 'initialize_component');
    const blocked = await f.ai.chat(
      { conversationId: interactive.conversationId, message: '下一步' },
      f.actor,
    );
    assert.equal(blocked.proposals.length, 0);
    assert.equal(f.executeCount(), 0);
    await f.proposals.reject(interactive.proposals[0]!.id, f.actor);
    assert.equal(f.executeCount(), 0);
    const approved = await f.ai.chat(
      { conversationId: interactive.conversationId, message: '重新准备第一步' },
      f.actor,
    );
    await f.proposals.confirm(approved.proposals[0]!.id, f.actor);
    assert.equal(f.executeCount(), 1);
    const active = await f.ai.chat(
      { conversationId: interactive.conversationId, message: '开始下一步' },
      f.actor,
    );
    assert.equal(active.proposals.length, 0);
    assert.equal(f.executeCount(), 1);

    await f.policy.update({ mode: 'FULL_CONTROL', serverIds: [f.target.id] }, f.actor);
    const automatic = await f.ai.chat(
      {
        conversationId: (await f.ai.saveConversation(undefined, { mode: 'FULL_CONTROL' }, f.actor))
          .id,
        message: '巡检并初始化服务器',
      },
      f.actor,
    );
    assert.equal(automatic.tasks.length, 1);
    assert.equal(automatic.proposals.length, 0);
    assert.equal(f.executeCount(), 2);
    await assert.rejects(
      f.tools.read('inspect_servers', { serverIds: [randomUUID()] }, await f.policy.snapshot()),
      /未授权/,
    );
  } finally {
    await server.close();
    await f.close();
  }
});

test('sessions persist their own permissions and optional resources; a pending write cannot borrow another session grant', async () => {
  const f = await fixture();
  try {
    const reader = await f.ai.saveConversation(undefined, {}, f.actor);
    const writer = await f.ai.saveConversation(
      undefined,
      { mode: 'CONFIRM', resources: [{ kind: 'PROJECT', id: f.projectId }] },
      f.actor,
    );
    assert.equal(reader.effectiveMode, 'READ_ONLY');
    assert.deepEqual(reader.resources, []);
    assert.deepEqual(writer.resources, [{ kind: 'PROJECT', id: f.projectId }]);
    await assert.rejects(
      f.ai.saveConversation(writer.id, { mode: 'FULL_CONTROL' }, f.other),
      /不存在/,
    );
    await assert.rejects(
      f.ai.saveConversation(undefined, { mode: 'FULL_CONTROL' }, { ...f.other, role: 'VIEWER' }),
      /只读/,
    );
    await assert.rejects(
      f.ai.saveConversation(
        writer.id,
        { resources: [{ kind: 'PROJECT', id: randomUUID() }] },
        f.actor,
      ),
      /不存在/,
    );
    assert.equal((await f.ai.conversations(f.other.id)).length, 0);
    const prepared = await f.tools.prepare('execute_command', {
      serverIds: [f.target.id],
      command: 'uname -s',
    });
    prepared.conversationId = writer.id;
    const proposal = await f.proposals.create(prepared, await f.policy.snapshot(), f.actor);
    assert.deepEqual(await f.proposals.list(f.actor, reader.id), []);
    assert.equal((await f.proposals.list(f.actor, writer.id))[0]?.id, proposal.id);
    await f.ai.saveConversation(reader.id, { mode: 'FULL_CONTROL' }, f.actor);
    const changed = await f.ai.saveConversation(
      writer.id,
      { title: '查询记录', mode: 'READ_ONLY', resources: [] },
      f.actor,
    );
    assert.deepEqual(changed.resources, []);
    assert.equal(changed.title, '查询记录');
    await assert.rejects(f.proposals.confirm(proposal.id, f.actor), /只读/);
    assert.equal(f.executeCount(), 0);
    assert.deepEqual(
      (await f.proposals.list(f.actor)).find((item) => item.id === proposal.id)?.preview,
      {},
    );
    await f.policy.update({ mode: 'READ_ONLY' }, f.actor);
    const sessions = await f.ai.conversations(f.actor.id, f.actor.role);
    assert.equal(sessions.find((item) => item.id === reader.id)?.mode, 'FULL_CONTROL');
    assert.equal(sessions.find((item) => item.id === reader.id)?.effectiveMode, 'READ_ONLY');
  } finally {
    await f.close();
  }
});

test('global chat hides and does not replay prior resource results after grants change', async () => {
  const f = await fixture();
  try {
    const protectedName = 'restricted-project-125';
    await f.database.db
      .updateTable('projects')
      .set({ name: protectedName })
      .where('id', '=', f.projectId)
      .execute();
    await f.providers.create(
      {
        name: 'Mock',
        baseUrl: 'http://localhost:8000/v1',
        model: 'test',
        apiKey: 'mock-key',
        enabled: true,
        timeoutSeconds: 5,
      },
      f.actor.id,
    );
    const session = await f.ai.saveConversation(
      undefined,
      { resources: [{ kind: 'PROJECT', id: f.projectId }] },
      f.actor,
    );
    let rounds = 0;
    f.wire.complete = async (_connection, messages) => {
      rounds++;
      if (rounds === 1)
        return {
          content: null,
          tool_calls: [
            { id: 'query', type: 'function', function: { name: 'list_projects', arguments: '{}' } },
          ],
        };
      if (rounds === 2) {
        assert.ok(messages.some((m) => m.role === 'tool' && m.content?.includes(protectedName)));
        return { content: '查询结果 ' + protectedName };
      }
      assert.ok(!JSON.stringify(messages).includes(protectedName));
      assert.ok(!JSON.stringify(messages).includes('secret-legacy-branch'));
      return { content: '当前权限已生效' };
    };
    await f.ai.chat({ conversationId: session.id, message: '查询项目' }, f.actor);
    await f.ai.saveConversation(session.id, { resources: [] }, f.actor);
    const history = await f.ai.messages(session.id, f.actor);
    assert.ok(history.some((m) => m.role === 'ASSISTANT' && m.content.includes(protectedName)));
    assert.ok(history.some((m) => m.role === 'TOOL' && m.content.includes(protectedName)));
    await f.repository.addMessage(session.id, 'TOOL', {
      text: JSON.stringify({ kind: 'SOURCE_BRANCH', branch: 'secret-legacy-branch' }),
    });
    await f.policy.update({ mode: 'CONFIRM', projectIds: [] }, f.actor);
    const transcript = await f.ai.messages(session.id, f.actor);
    assert.ok(!JSON.stringify(transcript).includes(protectedName));
    assert.ok(!JSON.stringify(transcript).includes('secret-legacy-branch'));
    assert.ok(
      transcript.filter((m) => m.role !== 'USER').every((m) => m.content.includes('当前权限')),
    );
    assert.ok(transcript.some((m) => m.role === 'USER' && m.content === '查询项目'));
    await f.ai.chat({ conversationId: session.id, message: '继续' }, f.actor);
    assert.equal(rounds, 3);
  } finally {
    await f.close();
  }
});

test('old command-page history can be viewed and continued only inside its original grants', async () => {
  const f = await fixture();
  try {
    const { id, name, host, username } = f.target;
    await f.database.db
      .insertInto('servers')
      .values({
        id,
        name,
        host,
        username,
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
    // The deployed legacy database has unrelated project policies and no message fingerprints.
    await f.policy.update({ mode: 'CONFIRM', projectId: f.projectId, serverIds: [] }, f.actor);
    const session = await f.repository.createConversation(f.actor.id, '旧服务器巡检', undefined, {
      kind: 'COMMAND_TARGETS',
      serverIds: [id],
    });
    await f.repository.addMessage(session.id, 'USER', { text: '检查服务器' });
    await f.repository.addMessage(session.id, 'TOOL', {
      name: 'inspect_servers',
      text: 'old-inspection',
    });
    await f.repository.addMessage(session.id, 'ASSISTANT', { text: 'old-answer' });
    assert.deepEqual(
      (await f.ai.messages(session.id, f.actor)).map((m) => m.content),
      ['检查服务器', 'old-inspection', 'old-answer'],
    );
    await assert.rejects(f.ai.messages(session.id, f.other));
    await f.providers.create(
      {
        name: 'Mock',
        baseUrl: 'http://localhost:8000/v1',
        model: 'test',
        apiKey: 'mock-key',
        enabled: true,
        timeoutSeconds: 5,
      },
      f.actor.id,
    );
    f.wire.complete = async (_connection, messages) => {
      assert.ok(messages.some((m) => m.role === 'assistant' && m.content === 'old-answer'));
      return { content: '继续完成' };
    };
    await f.ai.chat({ conversationId: session.id, message: '继续' }, f.actor);
    await f.policy.update(
      { mode: 'CONFIRM', serverIds: [id], deniedActions: ['execute_command'] },
      f.actor,
    );
    assert.ok((await f.ai.messages(session.id, f.actor)).some((m) => m.content === 'old-answer'));
    await f.policy.update({ mode: 'CONFIRM', serverIds: [] }, f.actor);
    await assert.rejects(f.ai.messages(session.id, f.actor), /未授权/);
    await assert.rejects(
      f.ai.chat({ conversationId: session.id, message: '继续' }, f.actor),
      /未授权/,
    );
  } finally {
    await f.close();
  }
});

test('unsafe legacy tools also hide derived answers, including from model context', async () => {
  const f = await fixture();
  try {
    const { id, name, host, username } = f.target;
    await f.database.db
      .insertInto('servers')
      .values({
        id,
        name,
        host,
        username,
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
    const session = await f.repository.createConversation(f.actor.id, '旧会话', undefined, {
      kind: 'COMMAND_TARGETS',
      serverIds: [id],
    });
    await f.repository.addMessage(session.id, 'TOOL', {
      name: 'execute_command',
      text: 'private-tool',
    });
    await f.repository.addMessage(session.id, 'ASSISTANT', { text: 'private-answer' });
    await f.policy.update(
      { mode: 'CONFIRM', serverIds: [id], deniedActions: ['execute_command'] },
      f.actor,
    );
    assert.ok(
      (await f.ai.messages(session.id, f.actor)).every((m) => m.content.includes('当前权限')),
    );
    await f.providers.create(
      {
        name: 'Mock',
        baseUrl: 'http://localhost:8000/v1',
        model: 'test',
        apiKey: 'mock-key',
        enabled: true,
        timeoutSeconds: 5,
      },
      f.actor.id,
    );
    f.wire.complete = async (_connection, messages) => {
      assert.ok(!JSON.stringify(messages).includes('private-'));
      return { content: '当前可读' };
    };
    await f.ai.chat({ conversationId: session.id, message: '继续' }, f.actor);
    await f.repository.addMessage(session.id, 'ASSISTANT', { text: 'unsigned-after-new-grants' });
    assert.ok(
      !(await f.ai.messages(session.id, f.actor)).some(
        (m) => m.content === 'unsigned-after-new-grants',
      ),
    );
    const global = await f.repository.createConversation(f.actor.id, '旧无绑定会话');
    await f.repository.addMessage(global.id, 'ASSISTANT', { text: 'global-answer' });
    assert.ok((await f.ai.messages(global.id, f.actor))[0]?.content.includes('当前权限'));
    await f.policy.update({ mode: 'READ_ONLY' }, f.actor);
    assert.equal((await f.ai.messages(global.id, f.actor))[0]?.content, 'global-answer');
    await f.database.db
      .updateTable('users')
      .set({ role: 'VIEWER' })
      .where('id', '=', f.actor.id)
      .execute();
    assert.ok(
      (await f.ai.messages(global.id, { ...f.actor, role: 'VIEWER' }))[0]?.content.includes(
        '当前权限',
      ),
    );
  } finally {
    await f.close();
  }
});

test('downgrading a session while its provider is preparing a write blocks dispatch', async () => {
  const f = await fixture();
  const session = await f.ai.saveConversation(undefined, { mode: 'FULL_CONTROL' }, f.actor);
  try {
    await f.providers.create(
      {
        name: 'Mock',
        baseUrl: 'http://localhost:8000/v1',
        model: 'test',
        apiKey: 'mock-key',
        enabled: true,
        timeoutSeconds: 5,
      },
      f.actor.id,
    );
    await f.policy.update({ mode: 'FULL_CONTROL', serverIds: [f.target.id] }, f.actor);
    let rounds = 0;
    f.wire.complete = async () => {
      if (++rounds === 1) {
        await f.ai.saveConversation(session.id, { mode: 'READ_ONLY' }, f.actor);
        return {
          content: null,
          tool_calls: [
            {
              id: 'install',
              type: 'function',
              function: {
                name: 'initialize_component',
                arguments: JSON.stringify({ serverIds: [f.target.id], component: 'docker' }),
              },
            },
          ],
        };
      }
      return { content: '本轮未执行。' };
    };
    const result = await f.ai.chat({ conversationId: session.id, message: '安装组件' }, f.actor);
    assert.deepEqual(result.tasks, []);
    assert.deepEqual(result.proposals, []);
    assert.equal(f.executeCount(), 0);
    const messages = await f.ai.messages(session.id, f.actor);
    assert.ok(
      messages.some((item) => item.role === 'TOOL' && item.content.includes('会话设置已变化')),
    );
  } finally {
    await f.close();
  }
});

test('command-center AI limits tools to its selected targets and requires initialization approval', async () => {
  const f = await fixture();
  let round = 0;
  const server = await upstream((body) => {
    assert.equal(body.tool_choice, 'required');
    assert.equal(body.parallel_tool_calls, false);
    if (++round > 1) {
      const reply = {
        id: 'ops-reply',
        type: 'function',
        function: {
          name: 'respond_to_operator',
          arguments: JSON.stringify({ message: '请核对所选服务器并确认安装方案。' }),
        },
      };
      return { body: { choices: [{ message: { content: null, tool_calls: [reply] } }] } };
    }
    assert.deepEqual(
      body.tools.map((tool: { function: { name: string } }) => tool.function.name).sort(),
      [
        'execute_command',
        'initialize_component',
        'inspect_servers',
        'list_server_images',
        'manage_image',
        'respond_to_operator',
      ],
    );
    const toolCalls = [
      ['inspect_servers', { serverIds: [randomUUID()] }],
      ['inspect_servers', {}],
      ['initialize_component', { component: 'docker' }],
    ].map(([name, args], index) => ({
      id: 'ops-' + index,
      type: 'function',
      function: { name, arguments: JSON.stringify(args) },
    }));
    return { body: { choices: [{ message: { content: null, tool_calls: toolCalls } }] } };
  });
  try {
    const { id, name, host, username } = f.target;
    await f.database.db
      .insertInto('servers')
      .values({
        id,
        name,
        host,
        username,
        created_at: Date.now(),
        updated_at: Date.now(),
      })
      .execute();
    await f.providers.create(
      {
        name: 'Ops Mock',
        baseUrl: server.url,
        model: 'test',
        apiKey: 'mock-key',
        timeoutSeconds: 5,
        enabled: true,
      },
      f.actor.id,
    );
    await f.policy.update({ mode: 'FULL_CONTROL', serverIds: [id] }, f.actor);
    const result = await f.ai.chat(
      {
        message: '查看磁盘占用并安装 Docker',
        conversationId: (
          await f.repository.createConversation(
            f.actor.id,
            '安装',
            undefined,
            { kind: 'COMMAND_TARGETS', serverIds: [id] },
            { mode: 'FULL_CONTROL' },
          )
        ).id,
      },
      f.actor,
    );
    assert.equal(f.executeCount(), 0);
    assert.equal(result.message, '请核对所选服务器并确认安装方案。');
    assert.equal(result.proposals[0]?.actionType, 'initialize_component');
    const history = await f.ai.messages(result.conversationId, f.actor);
    assert.ok(
      history.some(({ role, content }) => role === 'TOOL' && content.includes('超出当前选择')),
    );
    assert.ok(
      history.some(({ role, content }) => role === 'TOOL' && content.includes('"git":"available"')),
    );
    await f.proposals.confirm(result.proposals[0]!.id, f.actor);
    assert.equal(f.executeCount(), 1);
  } finally {
    await server.close();
    await f.close();
  }
});

test('FULL_CONTROL grants only the exact reviewed release or repository, with confirm and deny overrides', async () => {
  const f = await fixture();
  try {
    const grant = 'a'.repeat(64);
    const repo = randomUUID();
    const scope = {
      mode: 'FULL_CONTROL' as const,
      serverIds: [f.target.id],
      approvedPipelineHashes: [grant],
      repositoryIds: [repo],
    };
    await f.policy.update(scope, f.actor);
    const snapshot = await f.policy.snapshot();
    const release = {
      action: 'run_pipeline',
      serverIds: [f.target.id],
      projectId: f.projectId,
      repositoryId: repo,
    };
    assert.equal(
      f.policy.evaluate(f.actor, { ...release, aiApprovalHash: grant }, snapshot),
      'ALLOW',
    );
    assert.equal(
      f.policy.evaluate(f.actor, { ...release, aiApprovalHash: 'b'.repeat(64) }, snapshot),
      'REQUIRE_CONFIRM',
    );
    assert.equal(
      f.policy.evaluate(f.actor, { action: 'execute_command', serverIds: [f.target.id] }, snapshot),
      'REQUIRE_CONFIRM',
    );
    assert.equal(
      f.policy.evaluate(
        f.actor,
        { ...release, action: 'open_pull_request', serverIds: [] },
        snapshot,
      ),
      'ALLOW',
    );
    assert.throws(
      () => f.policy.evaluate(f.actor, { ...release, repositoryId: randomUUID() }, snapshot),
      /仓库不在/,
    );
    await f.policy.update(
      {
        ...scope,
        requireConfirmActions: ['open_pull_request'],
        deniedActions: ['initialize_component'],
      },
      f.actor,
    );
    const overridden = await f.policy.snapshot();
    assert.throws(
      () =>
        f.policy.evaluate(
          f.actor,
          { action: 'initialize_component', serverIds: [f.target.id] },
          {
            ...overridden,
          },
        ),
      /禁止/,
    );
    assert.equal(
      f.policy.evaluate(
        f.actor,
        { ...release, action: 'open_pull_request', serverIds: [] },
        overridden,
      ),
      'REQUIRE_CONFIRM',
    );
  } finally {
    await f.close();
  }
});

test('deployment diagnostics emit only allowlisted facts and fixed findings, never remote log text', () => {
  assert.deepEqual(
    parseDeploymentProbe('uid=0\nos=ubuntu\nnodeVersion=v24.2.0\nTOKEN=private\nos=bad output\n'),
    {
      uid: '0',
      os: 'ubuntu',
      nodeVersion: 'v24.2.0',
    },
  );
  const findings = diagnoseDeploymentFailure(
    'FAILED',
    'manifest unknown\ncould not get lock\nerror while loading shared libraries: libsample.so\nother-output-should-not-appear',
    127,
  );
  assert.deepEqual(
    findings.map(({ code }) => code),
    ['IMAGE_PULL', 'PACKAGE_BUSY', 'MISSING_LIBRARY', 'MISSING_TOOL'],
  );
  assert.doesNotMatch(JSON.stringify(findings), /libsample|other-output/);
  assert.equal(
    diagnoseDeploymentFailure('NEEDS_ATTENTION', 'command not found')[0]?.code,
    'STATE_UNCERTAIN',
  );
});

const gitBash = join(process.env.ProgramFiles ?? 'C:\\Program Files', 'Git', 'bin', 'bash.exe');
const probeShell = process.platform === 'win32' ? gitBash : '/bin/sh';
test(
  'package preflight ignores the idle Debian shutdown watcher and detects actual upgrades',
  {
    skip: !existsSync(probeShell),
  },
  () => {
    const watcher =
      'unattended-upgr /usr/bin/python3 /usr/share/unattended-upgrades/unattended-upgrade-shutdown --wait-for-signal';
    const run = (processes: string) =>
      parseDeploymentProbe(
        execFileSync(
          probeShell,
          [
            '-c',
            `processes=$1\nps() { printf '%s\\n' "$processes"; }\n${deploymentProbe}`,
            'fixture',
            processes,
          ],
          { encoding: 'utf8', windowsHide: true },
        ),
      );
    assert.equal(run(watcher).packageActivity, undefined);
    assert.equal(
      run(`${watcher}\nunattended-upgr /usr/bin/python3 /usr/bin/unattended-upgrade`)
        .packageActivity,
      'busy',
    );
    assert.equal(run(`${watcher}\napt-get apt-get install docker.io`).packageActivity, 'busy');
    assert.equal(run(`${watcher}\ndpkg /usr/bin/dpkg --configure -a`).packageActivity, 'busy');
  },
);

test('AI confirms the review branch and PR separately and never writes in READ_ONLY', async () => {
  const f = await fixture();
  const repositoryId = randomUUID();
  let callNames = ['publish_source_branch', 'open_pull_request'];
  const server = await upstream((body) => {
    const messages = body.messages as { role: string }[];
    return {
      body: {
        choices: [
          {
            message: messages.some(({ role }) => role === 'tool')
              ? { content: '已检查代码变更步骤' }
              : {
                  content: null,
                  tool_calls: callNames.map((name, index) => ({
                    id: `source-change-${index}`,
                    type: 'function',
                    function: {
                      name,
                      arguments: JSON.stringify({ projectId: f.projectId, repositoryId }),
                    },
                  })),
                },
          },
        ],
      },
    };
  });
  try {
    await f.providers.create(
      {
        name: 'SourceMock',
        baseUrl: server.url,
        model: 'test',
        apiKey: 'mock-key',
        enabled: true,
        timeoutSeconds: 5,
      },
      f.actor.id,
    );
    await f.policy.update({ mode: 'READ_ONLY' }, f.actor);
    const read = await f.ai.chat({ message: '提出代码变更', projectId: f.projectId }, f.actor);
    assert.deepEqual(read.sourceChanges, []);
    assert.deepEqual(f.sourceWrites, []);
    await f.policy.update({ mode: 'CONFIRM', repositoryIds: [repositoryId] }, f.actor);
    const start = await f.ai.chat(
      {
        message: '建议修复',
        conversationId: (await f.ai.saveConversation(undefined, { mode: 'CONFIRM' }, f.actor)).id,
      },
      f.actor,
    );
    assert.equal(start.proposals.length, 1);
    assert.equal(start.proposals[0]!.actionType, 'publish_source_branch');
    const branch = await f.proposals.confirm(start.proposals[0]!.id, f.actor);
    assert.equal(branch.sourceChange?.kind, 'SOURCE_BRANCH');
    assert.deepEqual(f.sourceWrites, ['BRANCH']);
    callNames = ['open_pull_request'];
    const next = await f.ai.chat(
      { message: '提交 PR 待审', conversationId: start.conversationId },
      f.actor,
    );
    assert.equal(next.proposals.length, 1);
    await f.proposals.reject(next.proposals[0]!.id, f.actor);
    assert.deepEqual(f.sourceWrites, ['BRANCH']);
    await f.policy.update(
      { mode: 'FULL_CONTROL', serverIds: [f.target.id], repositoryIds: [repositoryId] },
      f.actor,
    );
    await f.ai.saveConversation(start.conversationId, { mode: 'FULL_CONTROL' }, f.actor);
    const full = await f.ai.chat(
      { message: '提交授权仓库的 PR', conversationId: start.conversationId },
      f.actor,
    );
    assert.equal(full.proposals.length, 0);
    assert.equal(full.sourceChanges.length, 1);
    assert.deepEqual(f.sourceWrites, ['BRANCH', 'PULL_REQUEST']);
  } finally {
    await server.close();
    await f.close();
  }
});

test('a consumed proposal with a submission failure cannot be replayed', async () => {
  const f = await fixture();
  let attempts = 0;
  try {
    const prepared = await f.tools.prepare('execute_command', {
      serverIds: [f.target.id],
      command: 'uname -s',
    });
    const proposal = await f.proposals.create(prepared, await f.policy.snapshot(), f.actor);
    f.tools.execute = async () => {
      attempts++;
      throw new Error('simulated interruption');
    };
    await assert.rejects(f.proposals.confirm(proposal.id, f.actor), /不会自动重试/);
    await assert.rejects(f.proposals.confirm(proposal.id, f.actor), /已处理/);
    assert.equal(attempts, 1);
    assert.equal((await f.proposals.list(f.actor))[0]!.status, 'APPROVED');
  } finally {
    await f.close();
  }
});

test('a provider key without an sk prefix cannot be echoed through actionable tool arguments or tool metadata', async () => {
  const f = await fixture();
  const key = 'CUSTOM_KEY_1234567890';
  let calls = 0;
  const server = await upstream(() => {
    calls++;
    return calls === 1
      ? {
          body: {
            choices: [
              {
                message: {
                  content: null,
                  tool_calls: [
                    {
                      id: 'unsafe-command',
                      type: 'function',
                      function: {
                        name: 'execute_command',
                        arguments: JSON.stringify({
                          serverIds: [f.target.id],
                          command: `echo ${key}`,
                        }),
                      },
                    },
                    {
                      id: 'unsafe-label',
                      type: 'function',
                      function: { name: key, arguments: '{}' },
                    },
                  ],
                },
              },
            ],
          },
        }
      : { body: { choices: [{ message: { content: `refused ${key}` } }] } };
  });
  try {
    await f.providers.create(
      {
        name: 'Mock',
        baseUrl: server.url,
        model: 'test',
        apiKey: key,
        timeoutSeconds: 5,
        enabled: true,
      },
      f.actor.id,
    );
    const session = await f.ai.saveConversation(undefined, { mode: 'CONFIRM' }, f.actor);
    await assert.rejects(
      f.ai.chat({ conversationId: session.id, message: '检查系统' }, f.actor),
      (e: Error) => /Provider 凭据/.test(e.message) && !e.message.includes(key),
    );
    assert.equal(calls, 1);
    assert.deepEqual(await f.proposals.list(f.actor), []);
    assert.equal(f.executeCount(), 0);
    const rows = await f.repository.messages(session.id, f.actor.id);
    assert.equal(JSON.stringify(rows).includes(key), false);
    assert.equal(
      rows.some((r) => r.role === 'TOOL'),
      false,
    );
  } finally {
    await server.close();
    await f.close();
  }
});
