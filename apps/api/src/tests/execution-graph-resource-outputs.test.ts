import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { setTimeout as delay } from 'node:timers/promises';
import test from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { SimplifiedArtifactInput } from '../modules/execution-graphs/simplified-flow-definition';
import { flowTarget } from './helpers/flow-target';

test('FLOW_V2 exposes node and task logs and validates artifact ownership', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-graph-output-'));
  const initial = randomBytes(16).toString('hex');
  const password = randomBytes(16).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(dir, 'test.db'),
    DATA_DIR: dir,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: initial,
    WORKER_ENABLED: 'false',
  });
  const { AppModule } = await import('../app.module.js');
  const { workspaceRoot } = await import('../core/config.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { GraphRunnerService } =
    await import('../modules/execution-graphs/graph-runner.service.js');
  const { ArtifactPhysicalService } =
    await import('../modules/artifacts/artifact-physical.service.js');
  const { FlowWorkspaceService } =
    await import('../modules/execution-graphs/flow-workspace.service.js');
  const { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js');
  const app = (
    await Test.createTestingModule({ imports: [AppModule] }).compile()
  ).createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    if (process.env.VEYOPS_ARTIFACT_BROWSER)
      app.useStaticAssets(join(workspaceRoot, 'apps/web/dist'));
    await app.init();
    const api = request.agent(app.getHttpServer());
    const root = '/api/v1';
    await api
      .post(root + '/auth/login')
      .send({ username: 'root', password: initial })
      .expect(201);
    await api
      .post(root + '/auth/change-password')
      .send({ currentPassword: initial, newPassword: password })
      .expect(200);
    await api
      .post(root + '/auth/login')
      .send({ username: 'root', password })
      .expect(201);

    const create = async (path: string, slug: string): Promise<string> =>
      (
        await api
          .post(root + path)
          .send({ name: slug, slug })
          .expect(201)
      ).body.data.id;
    const projectId = await create('/projects', 'service-outputs');
    const otherId = await create('/projects', 'foreign-outputs');
    const serviceId = await create(`/projects/${projectId}/services`, 'valid-service');
    const foreignServiceId = await create(`/projects/${otherId}/services`, 'other-service');
    const serverId = await flowTarget(api);
    const workspace = app.get(FlowWorkspaceService);
    workspace.open = async (runId, placement) => ({
      runId,
      placement,
      path: '/tmp/fixture/' + runId,
    });
    const cleaned: string[] = [];
    let failAction = false;
    let failCleanup = false;
    const slug = 'complete-' + 'build'.repeat(25);
    const generatedVariable = 'VEYOPS_ARTIFACT_' + slug.toUpperCase().replace('-', '_');
    const stagedPath = '/tmp/verified-fixture-artifact';
    let usingHistorical: 'CURRENT_NAME' | 'LEGACY_ALIAS' | undefined;
    workspace.cleanup = async ({ runId }) => {
      if (failCleanup) throw new Error('Fixture cleanup failed');
      cleaned.push(runId);
    };
    workspace.command = async (current, options, context) => {
      assert.equal(options.variables?.values.VEYOPS_SERVICE_ID, serviceId);
      assert.equal(options.variables?.values.VEYOPS_PROJECT_SLUG, 'service-outputs');
      assert.equal(options.variables?.values.VEYOPS_SERVICE_SLUG, 'valid-service');
      assert.equal(
        options.variables?.values.VEYOPS_SERVICE_RUNTIME_NAME,
        'service-outputs.valid-service',
      );
      if (usingHistorical) {
        assert.equal(options.variables?.values[generatedVariable], stagedPath);
        assert.equal(
          options.variables?.values.VEYOPS_ARTIFACT_PACKAGE,
          usingHistorical === 'LEGACY_ALIAS' ? stagedPath : undefined,
        );
      }
      context.log('自动采集的脚本日志');
      if (failAction) throw new Error('Fixture shell failed after creating workspace');
      return { exitCode: 0, directory: current.path };
    };
    const graphPath = `${root}/projects/${projectId}/execution-graph`;
    const draft = (await api.get(graphPath).expect(200)).body.data;
    const saved = (
      await api
        .put(graphPath + '/draft')
        .send({
          expectedRevision: draft.revision,
          definition: {
            canvas: {
              model: 'FLOW_V2',
              templates: [],
              nodes: [
                {
                  id: 'start',
                  name: '开始',
                  type: 'START',
                  start: { execution: { serverId }, release: { serviceId } },
                },
                {
                  id: 'legacy-log',
                  name: '旧日志节点',
                  type: 'LOG',
                  message: '已有日志节点继续可读。',
                },
                {
                  id: 'shell',
                  name: '选择服务',
                  type: 'FUNCTION',
                  operation: 'SHELL',
                  shell: { command: 'printf ok' },
                },
                {
                  id: 'end',
                  name: '结束',
                  type: 'END',
                  finish: { workspaceRetention: 'ALWAYS_CLEAN' },
                },
              ],
              edges: [
                { from: 'start', to: 'legacy-log' },
                { from: 'legacy-log', to: 'shell' },
                { from: 'shell', to: 'end' },
              ],
              endpoints: [{ startId: 'start', endId: 'end' }],
            },
          },
        })
        .expect(200)
    ).body.data;
    const version = (
      await api
        .post(graphPath + '/publish')
        .send({ expectedRevision: saved.revision })
        .expect(201)
    ).body.data.publishedVersion;
    const worker = app.get(TaskWorkerService);
    const flow = graphPath + '/flows/start';
    const launch = async (
      runVersion = version,
      parameters?: Record<string, string>,
      afterEnqueue?: () => void,
    ) => {
      const args = { version: runVersion, ...(parameters && { inputs: { parameters } }) };
      const preview = (
        await api
          .post(flow + '/preview')
          .send(args)
          .expect(201)
      ).body.data;
      const run = (
        await api
          .post(flow + '/run')
          .send({
            ...args,
            expectedConfigurationHash: preview.configurationHash,
            idempotencyKey: randomUUID(),
          })
          .expect(201)
      ).body.data;
      afterEnqueue?.();
      for (let attempt = 0; attempt < 15; attempt++) {
        await worker.tick();
        const current = (await api.get(graphPath + '/runs/' + run.id).expect(200)).body.data;
        if (['SUCCESS', 'FAILED'].includes(current.status)) return current;
        await delay(20);
      }
      assert.fail('Service output flow did not settle');
    };

    const selected = await launch();
    assert.equal(selected.status, 'SUCCESS');
    assert.ok(cleaned.includes(selected.id));
    assert.equal(selected.simplified.workspaceState, 'CLEANED');
    assert.equal(selected.simplified.artifacts.length, 0);
    const logs = (runId: string, nodeId: string) => `/runs/${runId}/nodes/${nodeId}/logs`;
    const shellLog = (await api.get(graphPath + logs(selected.id, 'shell')).expect(200)).body.data;
    assert.equal(shellLog.source, 'TASK');
    assert.match(shellLog.content, /自动采集的脚本日志/);
    assert.doesNotMatch(shellLog.content, /VEYOPS_OUTPUT|PROJECT_SERVICE/);
    assert.equal(
      (
        await api
          .get(graphPath + logs(selected.id, 'shell') + '?offset=' + shellLog.nextOffset)
          .expect(200)
      ).body.data.content,
      '',
    );
    for (const [nodeId, message] of [
      ['start', '执行流已开始'],
      ['legacy-log', '已有日志节点继续可读'],
      ['end', '执行流已核对交付结果'],
    ]) {
      const log = (await api.get(graphPath + logs(selected.id, nodeId!)).expect(200)).body.data;
      assert.equal(log.source, 'NODE');
      assert.ok(log.content.includes(message));
    }
    await api
      .get(`${root}/projects/${otherId}/execution-graph` + logs(selected.id, 'shell'))
      .expect(404);
    await api.get(graphPath + logs(selected.id, 'shell') + '?offset=-1').expect(400);

    const publishPolicy = async (
      workspaceRetention: string,
      pathArtifactDefinitionIds?: string[],
      artifactInputs?: SimplifiedArtifactInput[],
    ) => {
      const graph = (await api.get(graphPath).expect(200)).body.data;
      graph.draft.canvas.nodes.find(({ id }: { id: string }) => id === 'start').start.artifacts =
        artifactInputs;
      graph.draft.canvas.nodes.find(({ id }: { id: string }) => id === 'end').finish = {
        workspaceRetention,
        artifacts: pathArtifactDefinitionIds?.map((artifactDefinitionId) => ({
          artifactDefinitionId,
        })),
      };
      const next = (
        await api
          .put(graphPath + '/draft')
          .send({ expectedRevision: graph.revision, definition: graph.draft })
          .expect(200)
      ).body.data;
      return (
        await api
          .post(graphPath + '/publish')
          .send({ expectedRevision: next.revision })
          .expect(201)
      ).body.data.publishedVersion as number;
    };
    const onFailure = await publishPolicy('KEEP_ON_FAILURE');
    const ok = await launch(onFailure);
    assert.equal(ok.status, 'SUCCESS');
    assert.ok(cleaned.includes(ok.id));
    failAction = true;
    const failed = await launch(onFailure);
    assert.equal(failed.status, 'FAILED');
    assert.equal(failed.simplified.workspaceState, 'RETAINED');
    assert.ok(!cleaned.includes(failed.id));
    failAction = false;
    const alwaysKeep = await launch(await publishPolicy('ALWAYS_KEEP'));
    assert.equal(alwaysKeep.simplified.workspaceState, 'RETAINED');
    assert.equal(alwaysKeep.simplified.artifacts.length, 0);
    assert.ok(!cleaned.includes(alwaysKeep.id));

    failAction = true;
    failCleanup = true;
    const deferred = await launch(await publishPolicy('ALWAYS_CLEAN'));
    assert.equal(deferred.status, 'FAILED');
    assert.equal(deferred.simplified.workspaceState, 'PENDING_CLEANUP');
    failCleanup = false;
    await app
      .get(DatabaseService)
      .db.updateTable('execution_flow_runs')
      .set({ workspace_cleanup_after: Date.now() - 1 })
      .where('id', '=', deferred.id)
      .execute();
    await app.get(GraphRunnerService).tick();
    assert.ok(cleaned.includes(deferred.id));
    const repaired = (await api.get(graphPath + '/runs/' + deferred.id).expect(200)).body.data;
    assert.equal(repaired.simplified.workspaceState, 'CLEANED');

    const selectedArtifact = (
      await api
        .post(root + '/projects/' + projectId + '/artifact-definitions')
        .send({ name: 'Complete snapshot', slug, kind: 'DIRECTORY', relativePath: '.' })
        .expect(201)
    ).body.data;
    const physical = app.get(ArtifactPhysicalService);
    const captures: string[] = [];
    physical.collectFlowPath = async ({ relativePath, instanceId, workspace: source }) => {
      assert.equal(relativePath, '.');
      captures.push(source.runId);
      return {
        kind: 'DIRECTORY',
        collection: 'WORK_DIRECTORY',
        location: 'SERVER_PATH',
        owner: 'MANAGED',
        serverId,
        hostKeyFingerprint: 'fixture',
        path: '/tmp/managed-artifacts/' + instanceId + '/payload',
        sourceRelativePath: '.',
        snapshotRunId: source.runId,
        snapshotMode: 'FULL',
        sha256: 'a'.repeat(64),
        sizeBytes: 42,
      };
    };
    failAction = false;
    const independent = await launch(await publishPolicy('ALWAYS_CLEAN', [selectedArtifact.id]));
    assert.equal(independent.status, 'SUCCESS');
    assert.equal(independent.simplified.workspaceState, 'CLEANED');
    assert.deepEqual(captures, [independent.id]);
    assert.deepEqual(
      independent.simplified.artifacts.map(
        ({
          artifactDefinitionId,
          temporary,
        }: {
          artifactDefinitionId: string;
          temporary: boolean;
        }) => [artifactDefinitionId, temporary],
      ),
      [[selectedArtifact.id, false]],
    );
    const catalog = (
      await api
        .get(root + '/artifacts')
        .query({ projectId, artifactDefinitionId: selectedArtifact.id })
        .expect(200)
    ).body.data;
    assert.equal(catalog.length, 1);
    assert.equal(catalog[0].workspaceReusable, true);

    const missing = new Set<string>();
    const transferred: string[] = [];
    const probes: string[] = [];
    physical.verify = async (p) => {
      probes.push(p.path!);
      return missing.has(p.path!)
        ? { status: 'MISSING', reason: '测试实物已删除' }
        : { status: 'AVAILABLE' };
    };
    physical.stageRemotePathArchive = async (p) => {
      assert.ok(!missing.has(p.path!));
      transferred.push(p.path!);
      return { mode: 'LOCAL', checksum: 'a'.repeat(64), sizeBytes: 42 };
    };
    workspace.stageArtifactInput = async (_workspace, _target, input, _context, transfer) => {
      assert.match(input.key, /^A_[A-F0-9]{32}$/);
      assert.equal(input.label, generatedVariable);
      await transfer('/tmp/test-input.tar.gz');
      return stagedPath;
    };
    const versionId = catalog[0].id;
    const input: SimplifiedArtifactInput = {
      artifactDefinitionId: selectedArtifact.id,
      source: 'RUN_PARAMETER',
    };
    usingHistorical = 'CURRENT_NAME';
    const parameterId = 'artifact:' + selectedArtifact.id;
    const canonical = await launch(await publishPolicy('ALWAYS_CLEAN', [], [input]), {
      [parameterId]: versionId,
    });
    assert.equal(canonical.status, 'SUCCESS');
    assert.equal(canonical.simplified.artifactInputs[0].environmentVariable, generatedVariable);
    assert.equal(canonical.simplified.artifactInputs[0].parameterId, parameterId);

    usingHistorical = 'LEGACY_ALIAS';
    const legacy = await launch(
      await publishPolicy('ALWAYS_CLEAN', [], [{ ...input, key: 'PACKAGE' }]),
      { 'artifact:PACKAGE': versionId },
    );
    assert.equal(legacy.status, 'SUCCESS');
    assert.equal(
      legacy.simplified.artifactInputs[0].legacyEnvironmentVariable,
      'VEYOPS_ARTIFACT_PACKAGE',
    );

    usingHistorical = 'CURRENT_NAME';
    const db = app.get(DatabaseService).db;
    const original = await db
      .selectFrom('artifacts')
      .selectAll()
      .where('id', '=', versionId)
      .executeTakeFirstOrThrow();
    const origin = JSON.parse(original.physical_json!);
    const replay = await publishPolicy('ALWAYS_CLEAN', [], [input]);
    const replayRequest = { version: replay, inputs: { parameters: { [parameterId]: versionId } } };
    const firstPreview = (
      await api
        .post(flow + '/preview')
        .send(replayRequest)
        .expect(201)
    ).body.data;
    assert.equal(firstPreview.simplified.artifactInputs[0].sourceRunId, original.graph_run_id);
    // 201 versions of a single definition, newest first, with the original still selectable.
    const newer = Array.from({ length: 200 }, (_, i) => ({
      ...original,
      id: randomUUID(),
      logical_artifact_id: null,
      physical_key: null,
      created_at: original.created_at + i + 1,
      storage_key: original.storage_key + '-page-' + i,
    }));
    const choices = root + '/artifacts/choices';
    const scope = {
      projectId,
      artifactDefinitionId: selectedArtifact.id,
      graphRunId: original.graph_run_id!,
      purpose: 'NAMED',
    };
    async function browserCheck(
      mode: 'version' | 'build' | 'complete' | 'partial',
      overrides: Record<string, unknown> = {},
    ) {
      if (!process.env.VEYOPS_ARTIFACT_BROWSER) return;
      if (!app.getHttpServer().listening) await app.listen(0, '127.0.0.1');
      await promisify(execFile)(
        process.execPath,
        [join(workspaceRoot, 'tools/acceptance/artifact-picker-browser.cjs')],
        {
          env: {
            ...process.env,
            VEYOPS_PICKER_FIXTURE: JSON.stringify({
              origin: await app.getUrl(),
              password,
              projectId,
              version: String(replay),
              field: parameterId,
              instanceId: versionId,
              runId: original.graph_run_id,
              mode,
              ...overrides,
            }),
          },
          timeout: 90000,
        },
      );
    }
    for (let i = 0; i < newer.length; i += 20)
      await db
        .insertInto('artifacts')
        .values(newer.slice(i, i + 20))
        .execute();
    try {
      const page = async (extra: Record<string, unknown>) =>
        (
          await api
            .get(choices)
            .query({ ...scope, ...extra })
            .expect(200)
        ).body.data;
      const first = await page({ limit: 200 });
      assert.equal(first.items.length, 200);
      const second = await page({ limit: 200, cursor: first.nextCursor });
      assert.deepEqual(
        second.items.map((r: { id: string }) => r.id),
        [versionId],
      );
      assert.equal(second.nextCursor, null);
      assert.equal((await page({ q: versionId })).items[0].id, versionId);
      await browserCheck('version');
      assert.equal(
        (
          await api
            .get(root + '/artifacts')
            .query({ projectId, recordId: versionId })
            .expect(200)
        ).body.data[0].id,
        versionId,
      );
      const grouped = (
        await api
          .get(root + '/artifacts/builds')
          .query({ projectId, definitions: selectedArtifact.id, q: original.graph_run_id })
          .expect(200)
      ).body.data;
      assert.deepEqual(
        grouped.items.map((b: { id: string }) => b.id),
        [original.graph_run_id],
      );
      await db
        .updateTable('artifacts')
        .set({ verification_status: 'MISSING' })
        .where(
          'id',
          'in',
          newer.map((r) => r.id),
        )
        .execute();
      assert.deepEqual(
        (await page({ limit: 1 })).items.map((r: { id: string }) => r.id),
        [versionId],
      );
      await browserCheck('build');
    } finally {
      await db
        .deleteFrom('artifacts')
        .where(
          'id',
          'in',
          newer.map((r) => r.id),
        )
        .execute();
    }
    const runCount = () =>
      db
        .selectFrom('execution_flow_runs')
        .select('id')
        .execute()
        .then((rows) => rows.length);
    const before = await runCount();
    const batchPreview = (await api.post(flow + '/preview-targets').send(replayRequest).expect(201))
      .body.data;
    missing.add(origin.path);
    const rejectedBatch = await api.post(flow + '/run-targets').send({
      ...replayRequest,
      expectedConfigurationHash: batchPreview.configurationHash,
      idempotencyKey: randomUUID(),
    });
    assert.equal(rejectedBatch.status, 409);
    assert.deepEqual(
      rejectedBatch.body.error.details.targetFailures.map(
        (failure: { serverId: string }) => failure.serverId,
      ),
      [serverId],
    );
    assert.equal(await runCount(), before);
    const selectionCheck = async (target: string) =>
      (
        await api
          .post(root + '/artifacts/' + versionId + '/check-selection')
          .send({ projectId, serverIds: [target] })
          .expect(201)
      ).body.data;
    assert.equal((await selectionCheck(serverId)).status, 'MISSING');
    assert.match((await selectionCheck(randomUUID())).reason, /执行目标不可用/);
    const unavailable = await api.post(flow + '/preview').send(replayRequest);
    assert.equal(unavailable.status, 409);
    assert.match(JSON.stringify(unavailable.body), /测试实物已删除/);
    await api
      .post(flow + '/run')
      .send({
        ...replayRequest,
        expectedConfigurationHash: firstPreview.configurationHash,
        idempotencyKey: randomUUID(),
      })
      .expect(409);
    assert.equal(await runCount(), before);
    assert.equal(
      (
        await db
          .selectFrom('artifacts')
          .select('verification_status')
          .where('id', '=', versionId)
          .executeTakeFirstOrThrow()
      ).verification_status,
      'MISSING',
    );

    missing.clear();
    const queued = await launch(replay, replayRequest.inputs.parameters, () =>
      missing.add(origin.path),
    );
    assert.equal(queued.status, 'FAILED');
    const failureLog = (await api.get(graphPath + logs(queued.id, 'shell')).expect(200)).body.data
      .content;
    assert.doesNotMatch(failureLog, /自动采集的脚本日志/);
    const copyId = randomUUID();
    const replicaServer = await flowTarget(api, false, '127.0.0.2');
    const copy = { ...origin, serverId: replicaServer, path: origin.path + '-replica' };
    const replica = {
      ...original,
      id: copyId,
      server_id: replicaServer,
      physical_json: JSON.stringify(copy),
      storage_key: original.storage_key + '-replica',
      physical_key: null,
    };
    await db.insertInto('artifacts').values(replica).execute();
    assert.ok(original.logical_artifact_id);
    const priorProbes = probes.length;
    await assert.rejects(
      app.get(GraphRunnerService).preview(projectId, 'start', replayRequest, {
        authorizePlan(scope) {
          assert.ok(scope.serverIds.includes(replicaServer));
          throw new Error('Replica outside authorized scope');
        },
      }),
      /Replica outside authorized scope/,
    );
    assert.equal(probes.length, priorProbes);
    const restored = await launch(replay, replayRequest.inputs.parameters);
    assert.equal(restored.status, 'SUCCESS');
    assert.equal(transferred.at(-1), copy.path);
    await db
      .updateTable('artifacts')
      .set({ physical_json: JSON.stringify({ ...copy, sha256: 'b'.repeat(64) }) })
      .where('id', '=', copyId)
      .execute();
    assert.equal((await api.post(flow + '/preview').send(replayRequest)).status, 409);

    const groupDefinitions: string[] = [];
    const versionsByRun = [new Map<string, string>(), new Map<string, string>()];
    for (const [i, slug] of ['compose-file', 'browser-frontend', 'browser-backend'].entries()) {
      const kind = i === 0 ? 'FILE' : 'DOCKER_IMAGE';
      const definition = (
        await api
          .post(root + '/projects/' + projectId + '/artifact-definitions')
          .send({ name: slug, slug, kind, ...(!i && { relativePath: 'compose.yaml' }) })
          .expect(201)
      ).body.data;
      groupDefinitions.push(definition.id);
      for (const [which, run] of [original.graph_run_id!, restored.id].entries()) {
        if (which === 1 && i === 2) continue;
        const id = randomUUID();
        const imageId = 'sha256:' + (which ? 'b' : 'a').repeat(64);
        const imageReference = slug + ':latest';
        const physical = i
          ? {
              kind,
              location: 'DOCKER_ENGINE',
              serverId,
              imageId,
              imageReference,
              platform: 'linux/amd64',
            }
          : { ...origin, path: '/fixture/compose.yaml', kind, fileName: 'compose.yaml' };
        await db
          .insertInto('artifacts')
          .values({
            ...original,
            id,
            logical_artifact_id: null,
            physical_key: null,
            artifact_definition_id: definition.id,
            artifact_kind: kind,
            artifact_type: kind,
            graph_run_id: run,
            graph_node_run_id: null,
            physical_json: JSON.stringify(physical),
            storage_type: i ? 'REMOTE_IMAGE' : 'REMOTE_FILE',
            storage_key: i ? imageReference : '/fixture/compose.yaml',
            image_digest: i ? imageId : null,
            verification_status: 'AVAILABLE',
            created_at: original.created_at + which + 1,
          })
          .execute();
        versionsByRun[which]!.set(definition.id, id);
      }
    }
    const groupVersion = await publishPolicy(
      'ALWAYS_CLEAN',
      [],
      groupDefinitions.map((artifactDefinitionId) => ({
        artifactDefinitionId,
        source: 'RUN_PARAMETER',
      })),
    );
    for (const [i, run] of [original.graph_run_id!, restored.id].entries()) {
      const data = (
        await api
          .get(root + '/artifacts/builds/' + run + '/versions')
          .query({ projectId, serviceId, definitions: groupDefinitions.join(',') })
          .expect(200)
      ).body.data;
      assert.deepEqual(
        data,
        groupDefinitions.map((definitionId) =>
          versionsByRun[i]!.has(definitionId)
            ? { definitionId, instanceId: versionsByRun[i]!.get(definitionId) }
            : { definitionId, reason: 'MISSING' },
        ),
      );
      const selectedIds = groupDefinitions.map(
        (def) => versionsByRun[i]!.get(def) ?? versionsByRun[0]!.get(def)!,
      );
      await browserCheck(i ? 'partial' : 'complete', {
        version: String(groupVersion),
        field: 'artifact:' + groupDefinitions[0],
        runId: run,
        completeRun: original.graph_run_id,
        selectedIds,
      });
    }

    const { revision, draft: current } = (await api.get(graphPath).expect(200)).body.data;
    current.canvas.nodes[0].start.release.serviceId = foreignServiceId;
    current.canvas.nodes[0].start.artifacts = [];
    const validation = await api
      .post(graphPath + '/validate')
      .send({ definition: current })
      .expect(201);
    const [ownership] = validation.body.data.issues;
    assert.equal(ownership.fieldId, 'start.release.serviceId');
    assert.match(ownership.message, /不属于当前项目/);
    const rejected = await api
      .put(graphPath + '/draft')
      .send({ expectedRevision: revision, definition: current })
      .expect(200);
    await api
      .post(graphPath + '/publish')
      .send({ expectedRevision: rejected.body.data.revision })
      .expect(400);
  } finally {
    await app.close();
    await rm(dir, { recursive: true, force: true });
  }
});
