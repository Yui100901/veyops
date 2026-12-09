import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import test from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { SshOptions, SshTarget } from '../infrastructure/ssh/ssh.service';
import type { TaskPayload } from '../modules/tasks/tasks.types';
import type { AiWireMessage } from '../infrastructure/ai-provider/openai-compatible.service';
import { agentToolTurn } from './helpers/agent-tool-model';

test('versioned batch operations validate parameters, preserve snapshots and stop a failed precheck', async (t) => {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-batch-'));
  const initialPassword = 'batch-fixture-initial-password';
  const password = 'batch-fixture-password';
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = join(directory, 'test.db');
  process.env.DATA_DIR = directory;
  process.env.ENCRYPTION_KEY = randomBytes(32).toString('hex');
  process.env.WORKER_ENABLED = 'false';
  process.env.ADMIN_PASSWORD = initialPassword;

  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { SshService } = await import('../infrastructure/ssh/ssh.service.js');
  const { OpenAiCompatibleService } =
    await import('../infrastructure/ai-provider/openai-compatible.service.js');
  const { deploymentProbe, initializationPlans } =
    await import('../modules/ai/ai-deployment-tools.service.js');
  const { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js');
  const executed: string[] = [];
  const assistantRequests: string[] = [];
  const generalAnswer = '先用 df -h 确认占用较高的分区。\n再用 du 检查对应目录。';
  let conversationTool = 'suggest_operation_plan';
  const assistantResponses: unknown[] = [
    { existingPlanId: initializationPlans.nginx },
    {
      name: 'Install Nginx on Linux',
      actions: [{ type: 'INSTALL_PACKAGES', packages: { 'apt-get': ['nginx'], dnf: ['nginx'] } }],
    },
    {
      name: 'Portable Nginx plan',
      actions: [
        {
          type: 'INSTALL_PACKAGES',
          packages: { 'apt-get': ['nginx'], dnf: ['nginx'], apk: ['nginx'] },
        },
      ],
    },
    { actions: [], notes: generalAnswer },
  ];
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue({
      execute: async (target: SshTarget, command: string, options: SshOptions) => {
        executed.push(command);
        if (command === deploymentProbe) {
          const facts =
            target.host === 'replacement.test'
              ? 'os=rocky\ndnf=available'
              : 'os=ubuntu\napt-get=available';
          options.onData?.(`${facts}\nuid=0\ninit=systemd\nprobeComplete=1\n`, 'stdout');
        }
        return { exitCode: command.endsWith('\nfalse') ? 9 : 0 };
      },
    })
    .overrideProvider(OpenAiCompatibleService)
    .useValue({
      complete: async (_connection: unknown, messages: AiWireMessage[], tools?: unknown[]) => {
        if (tools?.length) return agentToolTurn(messages, conversationTool);
        assistantRequests.push(messages[1]!.content!);
        return { content: JSON.stringify(assistantResponses.shift()) };
      },
    })
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const api = request.agent(app.getHttpServer());
    await api
      .post('/api/v1/auth/login')
      .send({ username: 'root', password: initialPassword })
      .expect(201);
    await api
      .post('/api/v1/auth/change-password')
      .send({ currentPassword: initialPassword, newPassword: password })
      .expect(200);
    await api.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    const credential = await api
      .post('/api/v1/credentials')
      .send({ name: 'Fixture', type: 'SSH_PASSWORD', secret: { password: 'fixture' } })
      .expect(201);
    const server = await api
      .post('/api/v1/servers')
      .send({
        name: 'Fixture target',
        host: '127.0.0.1',
        username: 'tester',
        credentialId: credential.body.data.id,
        hostKeyFingerprint: '0'.repeat(64),
      })
      .expect(201);
    const parameters = [
      { name: 'MESSAGE', type: 'STRING', required: true },
      { name: 'RETRIES', type: 'NUMBER', defaultValue: 0 },
      { name: 'CHECK', type: 'BOOLEAN', defaultValue: false },
    ];
    const command = 'printf "%s\n" "$VEYOPS_PARAM_MESSAGE"';
    await api.get('/api/v1/command-templates').expect(404);
    const defaults = (await api.get('/api/v1/system').expect(200)).body.data;
    assert.equal(defaults.maxConcurrentFlowsPerServer, 10);
    assert.equal(defaults.defaultOperationFailurePolicy, 'CONTINUE');
    assert.equal(defaults.defaultOperationTimeoutSeconds, 300);
    await api
      .patch('/api/v1/system')
      .send({
        defaultMaxParallelTargets: 4,
        defaultOperationFailurePolicy: 'STOP',
        defaultOperationTimeoutSeconds: 42,
      })
      .expect(200);
    const literal = "it's `literal`";
    const commandTask = await api
      .post('/api/v1/commands/execute')
      .send({ confirmed: true, serverIds: [server.body.data.id], command: 'hostname' })
      .expect(201);
    const db = app.get(DatabaseService).db;
    const stored = await db
      .selectFrom('tasks')
      .select('payload_json')
      .where('id', '=', commandTask.body.data.id)
      .executeTakeFirstOrThrow();
    const commandPayload = JSON.parse(stored.payload_json) as TaskPayload;
    assert.equal(commandPayload.timeout, 42);
    assert.equal(commandPayload.maxParallel, 4);
    assert.equal(commandPayload.failurePolicy, 'CONTINUE');
    assert.equal(commandPayload.steps[0].command, 'hostname');
    await api.post(`/api/v1/tasks/${commandTask.body.data.id}/cancel`).expect(201);

    const planDefinition = {
      name: 'Checked maintenance',
      parameters,
      preChecks: [{ name: 'Ready', command: 'false' }],
      steps: [{ name: 'Maintenance', command }],
      postChecks: [{ name: 'Verified', command: 'true' }],
    };
    const plan = await api.post('/api/v1/operation-plans').send(planDefinition).expect(201);
    const planPath = '/api/v1/operation-plans/' + plan.body.data.id;
    const directTarget = { confirmed: true, serverIds: [server.body.data.id], version: 1 };
    await api
      .post(planPath + '/run')
      .send(directTarget)
      .expect(400);
    await api
      .post(planPath + '/run')
      .send({ ...directTarget, parameters: { MESSAGE: 1 } })
      .expect(400);
    await api
      .post(planPath + '/run')
      .send({
        ...directTarget,
        parameters: { MESSAGE: 'hi', UNKNOWN: true },
      })
      .expect(400);
    const operator = request.agent(app.getHttpServer());
    const operatorAccount = { username: 'plan-operator', password: initialPassword };
    const user = await api
      .post('/api/v1/users')
      .send({ ...operatorAccount, role: 'OPERATOR' })
      .expect(201);
    await operator.post('/api/v1/auth/login').send(operatorAccount).expect(201);
    await operator
      .post('/api/v1/auth/change-password')
      .send({ currentPassword: initialPassword, newPassword: password })
      .expect(200);
    await operator
      .post('/api/v1/auth/login')
      .send({ ...operatorAccount, password })
      .expect(201);
    const group = await api
      .post('/api/v1/server-groups')
      .send({ name: 'Maintenance group', serverIds: [server.body.data.id] })
      .expect(201);
    const selection = { groupIds: [group.body.data.id] };
    const preview = await operator.post('/api/v1/commands/preview').send(selection).expect(201);
    const confirmedPlan = {
      ...selection,
      strategy: 'SEQUENTIAL',
      confirmed: true,
      parameters: { MESSAGE: literal },
      version: 1,
      expectedTargetHash: preview.body.data.targetHash,
    };
    const existingTaskCount = (await api.get('/api/v1/tasks').expect(200)).body.data.length;
    await api
      .patch('/api/v1/users/' + user.body.data.id)
      .send({ role: 'VIEWER' })
      .expect(200);
    await operator
      .post(planPath + '/run')
      .send(confirmedPlan)
      .expect(401);
    await operator
      .post('/api/v1/auth/login')
      .send({ ...operatorAccount, password })
      .expect(201);
    await operator.get(planPath + '/versions').expect(200);
    await operator
      .post(planPath + '/run')
      .send(confirmedPlan)
      .expect(403);

    const replacement = await api
      .post('/api/v1/servers')
      .send({
        name: 'Replacement target',
        host: 'replacement.test',
        username: 'tester',
        credentialId: credential.body.data.id,
        hostKeyFingerprint: '1'.repeat(64),
      })
      .expect(201);
    await api
      .patch('/api/v1/server-groups/' + group.body.data.id)
      .send({ name: 'Maintenance group', serverIds: [replacement.body.data.id] })
      .expect(200);
    await api
      .post(planPath + '/run')
      .send(confirmedPlan)
      .expect(409);
    assert.equal((await api.get('/api/v1/tasks').expect(200)).body.data.length, existingTaskCount);
    const refreshed = await api.post('/api/v1/commands/preview').send(selection).expect(201);
    assert.deepEqual(
      refreshed.body.data.targets.map((target: { id: string }) => target.id),
      [replacement.body.data.id],
    );
    await api
      .patch(planPath)
      .send({ ...planDefinition, name: 'Updated maintenance', preChecks: [] })
      .expect(200);
    const task = await api
      .post(planPath + '/run')
      .send({ ...confirmedPlan, expectedTargetHash: refreshed.body.data.targetHash })
      .expect(201);
    assert.equal(task.body.data.name, 'Checked maintenance · v1');
    await api.delete(planPath).expect(200);
    const worker = app.get(TaskWorkerService);
    await worker.tick();
    for (let attempt = 0; attempt < 100; attempt++) {
      const detail = await api.get(`/api/v1/tasks/${task.body.data.id}`).expect(200);
      if (detail.body.data.status === 'FAILED') break;
      await sleep(20);
    }
    const failed = await api.get(`/api/v1/tasks/${task.body.data.id}`).expect(200);
    assert.equal(failed.body.data.status, 'FAILED');
    assert.equal(executed.length, 1);
    assert.match(executed[0], /\nfalse$/);
    const savedPlanTask = await db
      .selectFrom('tasks')
      .select('payload_json')
      .where('id', '=', task.body.data.id)
      .executeTakeFirstOrThrow();
    const planPayload = JSON.parse(savedPlanTask.payload_json) as TaskPayload;
    assert.equal(planPayload.maxParallel, 4);
    assert.equal(planPayload.failurePolicy, 'STOP');
    assert.equal(planPayload.timeout, 42);
    assert.equal(
      planPayload.steps[1].command,
      "export VEYOPS_PARAM_MESSAGE='it'\"'\"'s `literal`'\nexport VEYOPS_PARAM_RETRIES='0'\nexport VEYOPS_PARAM_CHECK='false'\n" +
        command,
    );
    assert.deepEqual(
      planPayload.targets.map(({ id }) => id),
      [replacement.body.data.id],
    );
    assert.deepEqual(
      planPayload.steps.map(({ name }) => name),
      ['前置检查 · Ready', 'Maintenance', '执行后验证 · Verified'],
    );
    const temporaryCommand = await api
      .post('/api/v1/commands/execute')
      .send({
        ...selection,
        confirmed: true,
        expectedTargetHash: refreshed.body.data.targetHash,
        command: 'hostname',
      })
      .expect(201);
    const reuse = '/api/v1/tasks/' + temporaryCommand.body.data.id + '/command-reuse';
    const draft = (await api.get(reuse).expect(200)).body.data;
    assert.equal(draft.command, 'hostname');
    assert.deepEqual(draft.selection, selection);
    assert.equal(draft.previousTargetHash, refreshed.body.data.targetHash);
    assert.deepEqual(
      draft.previousTargets.map(({ id }: { id: string }) => id),
      [replacement.body.data.id],
    );
    await operator.get(reuse).expect(403);
    assert.equal(JSON.stringify(draft).includes(credential.body.data.id), false);

    const nativeDefinition = {
      name: 'Canvas maintenance',
      parameters: [{ name: 'MESSAGE', type: 'STRING', required: true }],
      chain: {
        nodes: [
          { id: 'start', type: 'START', name: 'Start', x: 32, y: 50 },
          { id: 'system', type: 'CONDITION', name: 'System', x: 270, y: 50, fact: 'OS' },
          { id: 'inspect', type: 'COMMAND', name: 'Inspect', x: 508, y: 50, command },
          { id: 'end', type: 'END', name: 'End', x: 746, y: 50 },
        ],
        edges: [
          { from: 'start', to: 'system' },
          { from: 'system', to: 'inspect', when: 'debian' },
          { from: 'inspect', to: 'end' },
        ],
      },
    };
    const nativePlan = await api.post('/api/v1/operation-plans').send(nativeDefinition).expect(201);
    const nativePath = '/api/v1/operation-plans/' + nativePlan.body.data.id;
    assert.deepEqual(nativePlan.body.data.chain, nativeDefinition.chain);
    await api
      .patch(nativePath)
      .send({ ...nativeDefinition, name: 'Canvas maintenance updated' })
      .expect(200);
    const versions = (await api.get(nativePath + '/versions').expect(200)).body.data;
    assert.deepEqual(
      versions.map(({ version }: { version: number }) => version),
      [2, 1],
    );
    assert.deepEqual(versions[1].chain, nativeDefinition.chain);
    const nativeTask = await api
      .post(nativePath + '/run')
      .send({ ...confirmedPlan, expectedTargetHash: refreshed.body.data.targetHash })
      .expect(201);
    assert.equal(nativeTask.body.data.name, 'Canvas maintenance · v1');
    const nativePayload = await db
      .selectFrom('tasks')
      .select('payload_json')
      .where('id', '=', nativeTask.body.data.id)
      .executeTakeFirstOrThrow();
    const nativeSnapshot = JSON.parse(nativePayload.payload_json) as TaskPayload;
    assert.deepEqual(nativeSnapshot.operationChain?.edges, nativeDefinition.chain.edges);
    assert.equal(
      nativeSnapshot.operationChain?.nodes.find(({ id }) => id === 'inspect')?.command,
      "export VEYOPS_PARAM_MESSAGE='it'\"'\"'s `literal`'\n" + command,
    );

    await api
      .post('/api/v1/ai/providers')
      .send({
        name: 'Fixture AI',
        baseUrl: 'http://127.0.0.1:9999/v1',
        model: 'fixture-model',
        apiKey: 'fixture-model-key',
      })
      .expect(201);
    const inspectStart = executed.length;
    await api.post('/api/v1/operation-plans/ai-assist').send({}).expect(404);
    async function suggest(input: { instructions: string; serverIds?: string[] }) {
      const { body } = await api
        .post('/api/v1/ai/chat')
        .send({ message: JSON.stringify(input) })
        .expect(201);
      const result = JSON.parse(body.data.message);
      assert.ok(!result.error, result.error);
      if (result.draftOnly) assert.deepEqual(body.data.drafts, [result]);
      return result;
    }
    const recommend = await suggest({
      serverIds: [server.body.data.id],
      instructions: '在所选服务器上使用包管理器安装 Nginx',
    });
    assert.equal(recommend.kind, 'RECOMMENDATION');
    assert.equal(recommend.plan.id, initializationPlans.nginx);
    assert.match(assistantRequests[0]!, /"packageManager":"apt-get"/);
    const suggestion = await suggest({
      serverIds: [server.body.data.id, replacement.body.data.id],
      instructions: '在所选服务器上使用包管理器安装 Nginx',
    });
    assert.equal(suggestion.type, 'OPERATION_PLAN');
    assert.deepEqual(
      suggestion.definition.canvas.nodes
        .find(({ type }: { type: string }) => type === 'CONDITION')
        .branch.cases.map(({ value }: { value: string }) => value),
      ['apt-get', 'dnf'],
    );
    assert.match(assistantRequests[1]!, /"packageManager":"dnf"/);
    assert.equal(assistantRequests[1]!.includes(initializationPlans.nginx), false);
    const portable = await suggest({
      instructions: '创建可在不同 Linux 发行版上安装 Nginx 的执行链',
    });
    assert.equal(portable.type, 'OPERATION_PLAN');
    const condition = portable.definition.canvas.nodes.find(
      ({ type }: { type: string }) => type === 'CONDITION',
    );
    assert.equal(condition.branch.targetFact, 'PACKAGE_MANAGER');
    assert.deepEqual(
      condition.branch.cases.map(({ value }: { value: string }) => value),
      ['apt-get', 'dnf', 'apk'],
    );
    const portableRequest = JSON.parse(assistantRequests[2]!);
    assert.equal(portableRequest.targetMode, 'PORTABLE');
    assert.deepEqual(portableRequest.targets, []);
    assert.deepEqual(portableRequest.existingPlans, []);
    const answer = await suggest({ instructions: '如何排查磁盘占用？' });
    assert.deepEqual(answer, { kind: 'ADVICE', notes: generalAnswer, targets: [] });
    assert.deepEqual(JSON.parse(assistantRequests[3]!), {
      instructions: '如何排查磁盘占用？',
      targetMode: 'PORTABLE',
      targets: [],
      existingPlans: [],
    });
    assert.deepEqual(executed.slice(inspectStart), [
      deploymentProbe,
      deploymentProbe,
      deploymentProbe,
    ]);

    const project = (
      await api
        .post('/api/v1/projects')
        .send({
          name: 'Agent draft fixture',
          slug: 'agent-draft-fixture',
        })
        .expect(201)
    ).body.data;
    await api
      .post('/api/v1/projects/' + project.id + '/execution-graph/ai-draft')
      .send({})
      .expect(404);
    conversationTool = 'draft_execution_graph';
    assistantResponses.push({
      name: 'Workspace check',
      steps: [{ name: 'Read current directory', command: 'pwd' }],
      service: { name: 'Web app', slug: 'web', serviceType: 'WEB' },
    });
    const draftResponse = await api
      .post('/api/v1/ai/chat')
      .send({
        message: JSON.stringify({
          projectId: project.id,
          instructions: '创建查看工作目录的执行链并建议关联服务',
          suggestService: true,
        }),
      })
      .expect(201);
    const [graphDraft] = draftResponse.body.data.drafts;
    assert.ok(graphDraft, draftResponse.body.data.message);
    assert.equal(graphDraft.type, 'PROJECT_GRAPH');
    assert.equal(graphDraft.draftOnly, true);
    assert.equal(graphDraft.projectId, project.id);
    assert.equal(graphDraft.definition.proposedService.slug, 'web');
    assert.equal(
      graphDraft.definition.canvas.nodes.some(
        (node: { shell?: { command: string } }) => node.shell?.command === 'pwd',
      ),
      true,
    );
    assert.deepEqual(
      (await api.get('/api/v1/projects/' + project.id).expect(200)).body.data.services,
      [],
    );
    async function agentRead(action: string, args: Record<string, unknown>) {
      conversationTool = action;
      const { body } = await api
        .post('/api/v1/ai/chat')
        .send({ message: JSON.stringify(args) })
        .expect(201);
      return JSON.parse(body.data.message);
    }
    await t.test(
      'task discovery and attachments honor both graph snapshot repository formats',
      async () => {
        const repo = randomUUID();
        const { id: owner } = await db
          .selectFrom('users')
          .select('id')
          .where('username', '=', 'root')
          .executeTakeFirstOrThrow();
        const taskIds: string[] = [];
        for (const payload of [
          {
            simplifiedAction: {
              plan: {
                sources: [{ id: 'checkout', directory: 'site', source: { repositoryId: repo } }],
              },
            },
          },
          { graphModule: { type: 'CHECKOUT', source: { repositoryId: repo } } },
        ]) {
          const id = randomUUID();
          await db
            .insertInto('tasks')
            .values({
              id,
              task_type: 'GRAPH_MODULE',
              created_by: owner,
              project_id: project.id,
              name: 'Repository scoped task',
              payload_json: JSON.stringify(payload),
              created_at: Date.now(),
              updated_at: Date.now(),
            })
            .execute();
          taskIds.push(id);
        }
        const visible = await agentRead('list_tasks', {});
        for (const id of taskIds) assert.ok(visible.some((task: { id: string }) => task.id === id));
        await api
          .patch('/api/v1/ai/policies')
          .send({ projectId: project.id, mode: 'READ_ONLY', repositoryIds: [] })
          .expect(200);
        const restricted = await agentRead('list_tasks', {});
        for (const id of taskIds) {
          assert.equal(
            restricted.some((task: { id: string }) => task.id === id),
            false,
          );
          for (const action of ['get_task', 'diagnose_deployment'])
            assert.match((await agentRead(action, { taskId: id })).error, /仓库不在 AI 授权范围/);
          await api
            .post('/api/v1/ai/conversations')
            .send({ resources: [{ kind: 'TASK', id }] })
            .expect(403);
        }
      },
    );
    await t.test(
      'archived plans and plans attached to a deleted project are excluded from agent reads',
      async () => {
        const planId = (
          await api
            .post('/api/v1/operation-plans')
            .send({
              name: 'Scoped draft',
              description: 'Scope test',
              category: 'CUSTOM',
              projectId: project.id,
              canvas: portable.definition.canvas,
            })
            .expect(201)
        ).body.data.id;
        assert.ok(
          (await agentRead('list_operation_plans', {})).some(
            (plan: { id: string }) => plan.id === planId,
          ),
        );
        assert.equal(
          (await agentRead('get_operation_plan', { operationPlanId: planId })).name,
          'Scoped draft',
        );
        await api.delete('/api/v1/projects/' + project.id).expect(200);
        assert.equal(
          (await agentRead('list_operation_plans', {})).some(
            (plan: { id: string }) => plan.id === planId,
          ),
          false,
        );
        assert.match(
          (await agentRead('get_operation_plan', { operationPlanId: planId })).error,
          /项目不存在/,
        );
        assistantResponses.push({ existingPlanId: planId, actions: [], notes: '没有匹配方案' });
        const afterArchive = await agentRead('suggest_operation_plan', {
          instructions: '查找适用于此服务器的 Scoped draft',
          serverIds: [server.body.data.id],
        });
        assert.equal(afterArchive.kind, 'UNAVAILABLE');
        assert.equal(
          JSON.parse(assistantRequests.at(-1)!).existingPlans.some(
            (plan: { id: string }) => plan.id === planId,
          ),
          false,
        );
        await api.delete(nativePath).expect(200);
        await api
          .post('/api/v1/ai/conversations')
          .send({ resources: [{ kind: 'OPERATION_PLAN', id: nativePlan.body.data.id }] })
          .expect(404);
        assert.match(
          (await agentRead('get_operation_plan', { operationPlanId: nativePlan.body.data.id }))
            .error,
          /资源不存在/,
        );
      },
    );
  } finally {
    await app.close();
    await rm(directory, { recursive: true, force: true });
  }
});
