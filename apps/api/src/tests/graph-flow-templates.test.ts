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
import { withIsolatedPostgres } from './helpers/isolated-postgres';

async function checkTemplates(databaseUrl?: string) {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-graph-templates-'));
  const password = randomBytes(16).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    ...(databaseUrl && { DATABASE_URL: databaseUrl }),
    DATABASE_PATH: join(dir, 'test.db'),
    DATA_DIR: dir,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    WORKER_ENABLED: 'false',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { AuditService } = await import('../modules/audit/audit.service.js');
  const { compileCanvas } = await import('../modules/execution-graphs/execution-graph-canvas.js');
  const { flowSelection } = await import('../modules/execution-graphs/graph-run-lifecycle.js');
  const entryNames = ['构建并部署', '仅构建', '仅部署'];
  const assertSharedCanvas = (canvas: GraphCanvas, startId: string, complete: boolean) => {
    assert.equal(canvas.model, 'FLOW_V2');
    assert.equal(canvas.nodes.length, complete ? 11 : 9);
    assert.equal(canvas.edges.length, complete ? 10 : 8);
    assert.equal(canvas.endpoints.length, 3);
    assert.equal(canvas.endpoints[0]?.startId, startId);
    assert.equal(new Set(canvas.endpoints.map(({ endId }) => endId)).size, 3);
    const { flows } = compileCanvas(canvas, false);
    assert.deepEqual(
      flows.map(({ name }) => name),
      entryNames,
    );
    const build = ['CHECKOUT', ...(complete ? ['CHECK'] : []), 'BUILD'];
    const release = complete ? ['SHELL', 'SHELL'] : ['SHELL'];
    assert.deepEqual(
      flows.map((flow) => {
        const { ordered, selected, incoming } = flowSelection(flow, {});
        assert.equal(ordered.length, selected.size);
        for (const [index, node] of ordered.slice(1).entries()) {
          assert.deepEqual(
            incoming.get(node.id)?.map(({ from }) => from),
            [ordered[index]!.id],
          );
        }
        return ordered.map(({ type }) => type);
      }),
      [
        ['START', ...build, ...release, 'END'],
        ['START', ...build, 'END'],
        ['START', ...release, 'END'],
      ],
    );
    const [delivery, buildOnly, releaseOnly] = flows;
    assert.equal(delivery?.nodes.at(-1)?.name, '发布结束');
    assert.equal(buildOnly?.nodes.at(-1)?.name, '构建结束');
    assert.equal(releaseOnly?.nodes.at(-1)?.name, '部署结束');
    assert.equal(releaseOnly?.nodes[0]?.start?.release, undefined);
    assert.deepEqual(releaseOnly?.nodes.at(-1)?.finish?.artifacts, []);
    assert.ok(
      canvas.nodes
        .filter(({ type }) => type === 'END')
        .every(({ finish }) => finish?.workspaceRetention === 'KEEP_ON_FAILURE'),
    );
  };
  const app = (
    await Test.createTestingModule({ imports: [AppModule] }).compile()
  ).createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    await app.init();
    const db = app.get(DatabaseService).db;
    const root = '/api/v1';
    const api = request.agent(app.getHttpServer());
    await api.post(`${root}/auth/login`).send({ username: 'root', password }).expect(201);
    const createProject = (slug: string) => api.post(`${root}/projects`).send({ name: slug, slug });
    const project = (await createProject('template-fixture').expect(201)).body.data;
    const path = `${root}/projects/${project.id}/execution-graph`;
    async function projectCatalog() {
      const { body } = await api
        .get(`${root}/delivery-flows`)
        .query({ projectId: project.id })
        .expect(200);
      assert.equal(body.data.length, 1);
      assert.equal(body.data[0].projectId, project.id);
      return body.data[0];
    }
    const draft = (await api.get(path).expect(200)).body.data;
    assert.equal(draft.firstReleaseAvailable, true);
    const setupProject = (await createProject('first-release-fixture').expect(201)).body.data;
    const setupBase = root + '/projects/' + setupProject.id;
    const setupGraph = setupBase + '/execution-graph';
    const setupRepo = (
      await api
        .post(setupBase + '/repositories')
        .send({ name: 'App', cloneUrl: 'https://git.example.test/app.git' })
        .expect(201)
    ).body.data;
    const setupService = (
      await api
        .post(setupBase + '/services')
        .send({ name: 'App', slug: 'app' })
        .expect(201)
    ).body.data;
    const requestSetup = {
      expectedRevision: 1,
      repositoryId: setupRepo.id,
      ref: { kind: 'BRANCH', value: 'main' },
      serviceId: setupService.id,
      wholeWorkspace: true,
      buildCommand: 'make build',
      deployCommand: 'make deploy',
    };
    await api
      .post(setupGraph + '/draft/first-release')
      .send({ ...requestSetup, dockerfilePath: 'Dockerfile' })
      .expect(400);
    assert.deepEqual(
      (await api.get(setupBase + '/artifact-definitions').expect(200)).body.data,
      [],
    );
    const firstDraft = (
      await api
        .post(setupGraph + '/draft/first-release')
        .send(requestSetup)
        .expect(201)
    ).body.data;
    assert.deepEqual((await api.get(setupGraph).expect(200)).body.data, firstDraft);
    assert.equal(firstDraft.firstReleaseAvailable, undefined);
    assert.equal(firstDraft.publishedVersion, null);
    await api
      .post(setupGraph + '/draft/first-release')
      .send(requestSetup)
      .expect(409);
    const [whole] = (await api.get(setupBase + '/artifact-definitions').expect(200)).body.data;
    assert.equal(whole.relativePath, '.');
    const configuredCanvas = firstDraft.draft.canvas as GraphCanvas;
    const { flows: setupFlows } = compileCanvas(configuredCanvas, true);
    const { simplifiedWorkspaceInput, simplifiedTriggerArtifactInputs } =
      await import('../modules/execution-graphs/simplified-flow-definition.js');
    for (const [index, flow] of setupFlows.entries()) {
      const start = flow.nodes.find((n) => n.type === 'START')!.start!;
      const finish = flow.nodes.find((n) => n.type === 'END')!.finish!;
      assert.equal(start.sources?.[0]?.repositoryId, index === 2 ? undefined : setupRepo.id);
      assert.equal(start.release?.serviceId, index === 1 ? undefined : setupService.id);
      assert.equal(finish.artifacts?.[0]?.artifactDefinitionId, index === 2 ? undefined : whole.id);
      assert.equal(start.artifacts?.[0]?.source, ['CURRENT', undefined, 'RUN_PARAMETER'][index]);
      assert.equal(start.artifacts?.[0]?.artifactDefinitionId, index === 1 ? undefined : whole.id);
      assert.equal(Boolean(simplifiedWorkspaceInput(flow)), index === 1);
      assert.equal(
        simplifiedTriggerArtifactInputs(flow).some((f) => f.id === 'workspaceArtifactId'),
        index === 1,
      );
    }
    const buildStart = configuredCanvas.nodes.find((n) => n.id === setupFlows[1]!.id)!;
    buildStart.start!.sources = [];
    await api
      .put(setupGraph + '/draft')
      .send({ expectedRevision: firstDraft.revision, definition: { canvas: configuredCanvas } })
      .expect(200);
    const reread = (await api.get(setupGraph).expect(200)).body.data;
    const rereadCanvas = reread.draft.canvas as GraphCanvas;
    assert.deepEqual(rereadCanvas.nodes.find((n) => n.id === buildStart.id)?.start?.sources, []);
    assert.equal(
      rereadCanvas.nodes.find((n) => n.id === setupFlows[0]!.id)?.start?.sources?.[0]?.repositoryId,
      setupRepo.id,
    );
    assert.equal(
      rereadCanvas.nodes.find((n) => n.operation === 'BUILD')?.build?.buildCommand,
      'make build',
    );
    const setupIssues = (
      await api
        .post(setupGraph + '/validate')
        .send({ definition: { canvas: rereadCanvas } })
        .expect(201)
    ).body.data.issues;
    assert.ok(
      setupIssues.some(
        (issue: { flowId: string; fieldId: string }) =>
          issue.flowId === buildStart.id && issue.fieldId === 'start.sources',
      ),
    );
    assert.equal(draft.revision, 1);
    assert.equal(draft.publishedVersion, null);
    const seed: GraphCanvas = draft.draft.canvas;
    assertSharedCanvas(seed, seed.nodes[0]!.id, false);
    assert.equal(seed.nodes[0]?.start?.execution, undefined);
    assert.equal(seed.nodes[4]?.finish?.saveWorkspace, undefined);
    assert.equal(seed.nodes[4]?.finish?.pathArtifactDefinitionIds, undefined);
    assert.deepEqual(seed.nodes[4]?.finish?.artifacts, []);
    assert.equal(Object.hasOwn(seed.nodes[4]!.finish!, 'retention'), false);
    assert.ok(
      seed.nodes.every(({ inputs, outputs }) => inputs === undefined && outputs === undefined),
    );
    assert.equal(seed.endpoints[0]?.inputBindings, undefined);
    const initialCatalog = await projectCatalog();
    assert.equal(initialCatalog.hasDraftChanges, true);
    assert.deepEqual(
      initialCatalog.flows.map(
        ({ id, inDraft, version }: { id: string; inDraft: boolean; version?: number }) => [
          id,
          inDraft,
          version,
        ],
      ),
      seed.endpoints.map(({ startId }) => [startId, true, undefined]),
    );
    assert.deepEqual((await api.get(path).expect(200)).body.data, draft);
    assert.deepEqual((await api.get(`${path}/runs`).expect(200)).body.data, []);
    const { flowTemplates } = (await api.get(`${path}/catalog`).expect(200)).body.data;
    assert.deepEqual(
      flowTemplates.map(({ id }: { id: string }) => id),
      ['MINIMAL_CI_CD', 'COMPLETE_CI_CD'],
    );
    for (const template of flowTemplates) {
      assert.deepEqual(
        template.entries.map(({ name }: { name: string }) => name),
        entryNames,
      );
      assert.deepEqual(template.artifactTypes, ['FILE', 'DIRECTORY', 'DOCKER_IMAGE']);
    }

    const expand = `${path}/draft/templates/expand`;
    const payload = { templateId: 'COMPLETE_CI_CD' };
    const minimal = (await api.post(expand).send({ templateId: 'MINIMAL_CI_CD' }).expect(201)).body
      .data;
    assertSharedCanvas(minimal.canvas, minimal.startId, false);
    const seedIds = new Set(seed.nodes.map(({ id }) => id));
    assert.ok(minimal.canvas.nodes.every(({ id }: { id: string }) => !seedIds.has(id)));
    const [left, right] = await Promise.all([
      api.post(expand).send(payload).expect(201),
      api.post(expand).send(payload).expect(201),
    ]);
    const complete = left.body.data.canvas as GraphCanvas;
    assertSharedCanvas(complete, left.body.data.startId, true);
    assertSharedCanvas(right.body.data.canvas, right.body.data.startId, true);
    assert.equal(complete.nodes.find(({ name }) => name === '发布健康检查')?.shell?.timeout, 30);
    assert.notEqual(left.body.data.startId, right.body.data.startId);
    assert.ok(
      left.body.data.canvas.nodes.some(
        (node: { id: string }) => node.id === left.body.data.startId,
      ),
    );
    const leftIds = new Set(left.body.data.canvas.nodes.map((node: { id: string }) => node.id));
    assert.ok(right.body.data.canvas.nodes.every((node: { id: string }) => !leftIds.has(node.id)));
    const dockerVariants = await Promise.all(
      ['MINIMAL_CI_CD', 'COMPLETE_CI_CD'].map(async (templateId) => {
        const { body } = await api
          .post(expand)
          .send({ templateId, artifactType: 'DOCKER_IMAGE' })
          .expect(201);
        const canvas = body.data.canvas as GraphCanvas;
        assertSharedCanvas(canvas, body.data.startId, templateId === 'COMPLETE_CI_CD');
        assert.equal(
          canvas.nodes.find(({ operation }) => operation === 'BUILD')?.build?.dockerfilePath,
          'Dockerfile',
        );
        assert.equal(canvas.nodes.find(({ name }) => name === '部署命令')?.operation, 'SHELL');
        return canvas;
      }),
    );
    const invalidId = await api
      .post(expand)
      .send({ ...payload, templateId: 'INVALID' })
      .expect(400);
    const invalidType = await api
      .post(expand)
      .send({ ...payload, artifactType: null })
      .expect(400);
    assert.equal(invalidId.body.error.details.fieldErrors[0].path[0], 'templateId');
    assert.equal(invalidType.body.error.details.fieldErrors[0].path[0], 'artifactType');
    await api
      .post(expand)
      .send({ ...payload, artifactType: 'FILE' })
      .expect(201);
    await api.post(expand).send({ templateId: 'CD_DEPLOY' }).expect(400);
    assert.deepEqual((await api.get(path).expect(200)).body.data, draft);
    assert.deepEqual((await api.get(`${path}/runs`).expect(200)).body.data, []);

    const viewerPassword = randomBytes(16).toString('hex');
    await api
      .post(`${root}/users`)
      .send({ username: 'template-viewer', password: viewerPassword, role: 'VIEWER' })
      .expect(201);
    const viewer = request.agent(app.getHttpServer());
    const changedPassword = randomBytes(16).toString('hex');
    await viewer
      .post(`${root}/auth/login`)
      .send({ username: 'template-viewer', password: viewerPassword })
      .expect(201);
    await viewer
      .post(`${root}/auth/change-password`)
      .send({ currentPassword: viewerPassword, newPassword: changedPassword })
      .expect(200);
    await viewer
      .post(`${root}/auth/login`)
      .send({ username: 'template-viewer', password: changedPassword })
      .expect(201);
    await viewer.get(`${path}/catalog`).expect(200);
    await viewer.post(expand).send(payload).expect(403);

    const save = (canvas: GraphCanvas, expectedRevision: number) =>
      api.put(`${path}/draft`).send({ expectedRevision, definition: { canvas } });
    const legacyDraft = structuredClone(draft.draft);
    legacyDraft.canvas.nodes[4]!.finish!.retention = 'RUN';
    legacyDraft.flows[0].nodes.at(-1)!.finish!.retention = 'RUN';
    await db
      .updateTable('execution_graphs')
      .set({ draft_json: JSON.stringify(legacyDraft) })
      .where('id', '=', draft.id)
      .execute();
    assert.deepEqual((await api.get(path).expect(200)).body.data, draft);
    await save(legacyDraft.canvas, draft.revision).expect(400);
    const saved = (await save(seed, draft.revision).expect(200)).body.data;
    await save(seed, draft.revision).expect(409);
    const { issues } = (
      await api
        .post(`${path}/validate`)
        .send({ definition: { canvas: seed } })
        .expect(201)
    ).body.data;
    assert.deepEqual(
      issues.map(
        ({ flowId, nodeId, fieldId }: { flowId: string; nodeId: string; fieldId: string }) => ({
          flowId,
          nodeId,
          fieldId,
        }),
      ),
      seed.endpoints.map(({ startId }, index) => ({
        flowId: startId,
        nodeId:
          index === 2 ? seed.nodes.find(({ operation }) => operation === 'SHELL')!.id : startId,
        fieldId: index === 2 ? 'shell.command' : 'start.sources.source.repositoryId',
      })),
    );
    await api.post(`${path}/publish`).send({ expectedRevision: saved.revision }).expect(400);

    const repository = (
      await api
        .post(`${root}/projects/${project.id}/repositories`)
        .send({ name: 'Template Git', cloneUrl: 'https://git.example.test/project.git' })
        .expect(201)
    ).body.data;
    const service = (
      await api
        .post(`${root}/projects/${project.id}/services`)
        .send({ name: 'Template service', slug: 'template' })
        .expect(201)
    ).body.data;
    const credential = (
      await api
        .post(`${root}/credentials`)
        .send({ name: 'Template SSH', type: 'SSH_PASSWORD', secret: { password: 'fixture' } })
        .expect(201)
    ).body.data;
    const target = (
      await api
        .post(`${root}/servers`)
        .send({
          name: 'Template target',
          host: 'ssh.example.test',
          port: 22,
          username: 'template',
          credentialId: credential.id,
          hostKeyFingerprint: 'a'.repeat(64),
        })
        .expect(201)
    ).body.data;
    const configured = (candidate: GraphCanvas) => {
      const canvas = structuredClone(candidate);
      for (const node of canvas.nodes) {
        if (node.start) {
          for (const source of node.start.sources ?? []) source.repositoryId = repository.id;
          node.start.execution = { serverId: target.id };
          if (node.id !== canvas.endpoints[1]!.startId)
            node.start.release = { serviceId: service.id };
        }
        if (node.operation === 'BUILD')
          node.build = node.build?.dockerfilePath
            ? { ...node.build, repoPath: 'project' }
            : { repoPath: 'project', buildCommand: 'mkdir -p dist' };
        if (node.operation === 'CHECK')
          node.shell = { ...node.shell, directory: 'project', command: 'test -d .' };
        if (node.operation === 'SHELL') node.shell = { ...node.shell, command: 'test -d .' };
      }
      return canvas;
    };
    const ready = configured(seed);
    const oldManaged = structuredClone(ready);
    for (const node of oldManaged.nodes) {
      if (node.start) delete node.start.artifacts;
      if (node.finish) delete node.finish.artifacts;
      if (node.operation === 'SHELL') {
        delete node.shell;
        node.operation = 'DEPLOY_ARTIFACT';
        node.deploy = { method: 'FILE' };
      }
    }
    const managedIssues = (
      await api
        .post(`${path}/validate`)
        .send({ definition: { canvas: oldManaged } })
        .expect(201)
    ).body.data.issues;
    assert.equal(managedIssues.length, 2);
    assert.ok(managedIssues.every(({ fieldId }: { fieldId: string }) => fieldId === 'operation'));
    assert.match(managedIssues[0].message, /旧受管发布节点/);

    const buildOnlyId = ready.endpoints[1]!.startId;
    const withoutTarget = structuredClone(ready);
    delete withoutTarget.nodes.find(({ id }) => id === buildOnlyId)!.start!.execution;
    const runtimeTargetCheck = await api
      .post(`${path}/validate`)
      .send({ definition: { canvas: withoutTarget } })
      .expect(201);
    assert.deepEqual(runtimeTargetCheck.body.data.issues, []);
    assert.equal(
      (await save(withoutTarget, saved.revision).expect(200)).body.data.draft.canvas.nodes.find(
        ({ id }: { id: string }) => id === buildOnlyId,
      ).start.execution,
      undefined,
    );

    ready.nodes.find(({ id }) => id === buildOnlyId)!.start!.sources = [];
    const missingRepository = await api
      .post(`${path}/validate`)
      .send({ definition: { canvas: ready } })
      .expect(201);
    assert.equal(missingRepository.body.data.issues[0]?.fieldId, 'start.sources');
    ready.nodes.find(({ id }) => id === buildOnlyId)!.start!.sources = [
      { id: 'source', repositoryId: repository.id },
    ];
    const savedReady = (await save(ready, saved.revision + 1).expect(200)).body.data;
    const oldDraft = JSON.parse(JSON.stringify(savedReady.draft));
    oldDraft.canvas.nodes[0].start.release.contentPath = 'project/dist';
    await db
      .updateTable('execution_graphs')
      .set({ draft_json: JSON.stringify(oldDraft) })
      .where('project_id', '=', project.id)
      .execute();
    const review = (await api.get(path).expect(200)).body.data;
    assert.equal(review.draftReviewRequired, true);
    assert.equal(review.draft.canvas.nodes[0].start.release.contentPath, undefined);
    await api.post(`${path}/publish`).send({ expectedRevision: review.revision }).expect(400);
    const readyDraft = (await save(review.draft.canvas, review.revision).expect(200)).body.data;
    assert.equal(readyDraft.draftReviewRequired, undefined);
    assert.deepEqual(
      readyDraft.draft.canvas.nodes.find(({ id }: { id: string }) => id === buildOnlyId).start
        .sources,
      [{ id: 'source', repositoryId: repository.id }],
    );
    const published = (
      await api.post(`${path}/publish`).send({ expectedRevision: readyDraft.revision }).expect(201)
    ).body.data;
    assert.equal(published.publishedVersion, 1);
    const buildEntry = (await projectCatalog()).flows.find(
      ({ id }: { id: string }) => id === buildOnlyId,
    );
    assert.equal(buildEntry.needsWorkspaceInput, false);
    assert.equal(buildEntry.supportsWorkspaceInput, true);

    const disconnected = structuredClone(ready);
    disconnected.nodes = disconnected.nodes.filter(({ id }) => id !== buildOnlyId);
    disconnected.edges = disconnected.edges.filter(({ from }) => from !== buildOnlyId);
    disconnected.endpoints = disconnected.endpoints.filter(
      ({ startId }) => startId !== buildOnlyId,
    );
    const unresolvedExit = await api
      .post(`${path}/validate`)
      .send({ definition: { canvas: disconnected } })
      .expect(201);
    assert.match(unresolvedExit.body.data.issues[0].message, /构建结束/);

    const ci = configured(complete);
    for (const docker of dockerVariants) {
      const validated = await api
        .post(`${path}/validate`)
        .send({ definition: { canvas: configured(docker) } })
        .expect(201);
      assert.deepEqual(validated.body.data.issues, []);
    }
    const ciValidated = await api
      .post(`${path}/validate`)
      .send({ definition: { canvas: ci } })
      .expect(201);
    assert.deepEqual(ciValidated.body.data.issues, []);
    const ciDraft = (await save(ci, published.revision).expect(200)).body.data;
    const pendingCatalog = await projectCatalog();
    assert.equal(pendingCatalog.hasDraftChanges, true);
    assert.equal(pendingCatalog.flows.length, 6);
    const active = pendingCatalog.flows.find(({ id }: { id: string }) => id === seed.nodes[0]!.id);
    assert.equal(active.version, published.publishedVersion);
    assert.equal(active.inDraft, false);
    const ciStartId = ci.endpoints[0]!.startId;
    const draftOnly = pendingCatalog.flows.find(({ id }: { id: string }) => id === ciStartId);
    assert.equal(draftOnly.inDraft, true);
    assert.equal(draftOnly.version, undefined);
    const ciPublished = (
      await api.post(`${path}/publish`).send({ expectedRevision: ciDraft.revision }).expect(201)
    ).body.data;
    const ciCatalog = await projectCatalog();
    assert.equal(ciCatalog.hasDraftChanges, false);
    assert.equal(ciCatalog.flows.length, 3);
    assert.equal(ciCatalog.flows[0].id, ciStartId);
    assert.equal(ciCatalog.flows[0].version, ciPublished.publishedVersion);
    assert.equal(ciCatalog.flows[0].inDraft, true);
    const mixed: GraphCanvas = {
      nodes: [
        { id: 'old-start', name: '已有流程', type: 'START' },
        { id: 'old-log', name: '原节点', type: 'LOG', message: '原配置' },
        { id: 'old-end', name: '原结束', type: 'END' },
        ...ci.nodes.map((node) => ({ ...node, model: 'FLOW_V2' as const })),
      ],
      edges: [
        { from: 'old-start', to: 'old-log' },
        { from: 'old-log', to: 'old-end' },
        ...ci.edges,
      ],
      endpoints: [
        { startId: 'old-start', endId: 'old-end', serviceId: service.id },
        ...ci.endpoints,
      ],
      templates: [],
    };
    await save(mixed, ciPublished.revision).expect(400);
    await api
      .post(`${path}/catalog`)
      .send({ definition: { canvas: mixed } })
      .expect(404);
    await api.get(`${path}/migration`).expect(404);
    const validation = (
      await api
        .post(`${path}/validate`)
        .send({ definition: { canvas: mixed } })
        .expect(201)
    ).body.data;
    assert.match(validation.issues[0].message, /FLOW_V2/);
    const graph = await db
      .selectFrom('execution_graphs')
      .selectAll()
      .where('project_id', '=', project.id)
      .executeTakeFirstOrThrow();
    const author = await db
      .selectFrom('users')
      .select('id')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    // Two open tabs share the parsed graph, but run heads must always reflect live history.
    const bulkRead = () =>
      api
        .get(root + '/delivery-flows')
        .query({ projectIds: [project.id, setupProject.id].join(',') })
        .expect(200);
    const latestFromTab = async () =>
      (await bulkRead()).body.data
        .find((entry: { projectId: string }) => entry.projectId === project.id)
        .flows.find((entry: { id: string }) => entry.id === ciStartId).latestRun;
    const historyAt = Date.now();
    const runIds = [randomUUID(), randomUUID()].sort();
    const historyRows = runIds.map((id, i) => ({
      id,
      project_id: project.id,
      graph_id: graph.id,
      version: ciPublished.publishedVersion,
      flow_id: ciStartId,
      flow_name: 'catalog fixture',
      created_by: author.id,
      idempotency_key: id,
      request_hash: 'a'.repeat(64),
      configuration_hash: 'b'.repeat(64),
      inputs_json: '{}',
      created_at: historyAt,
      status: i ? 'FAILED' : 'SUCCESS',
    }));
    await db.insertInto('execution_flow_runs').values(historyRows[0]!).execute();
    assert.equal((await latestFromTab()).id, runIds[0]);
    await db.insertInto('execution_flow_runs').values(historyRows[1]!).execute();
    for (const result of await Promise.all([latestFromTab(), latestFromTab()])) {
      assert.equal(result.id, runIds[1]);
      assert.equal(result.status, 'FAILED');
    }
    await api.delete(path + '/runs/' + runIds[1]).expect(200);
    assert.equal((await latestFromTab()).id, runIds[0]);
    await api.delete(path + '/runs/' + runIds[0]).expect(200);
    assert.equal(await latestFromTab(), undefined);
    const oldVersion = ciPublished.publishedVersion + 1;
    const oldDefinition = JSON.stringify(compileCanvas(mixed, true));
    await db
      .insertInto('execution_graph_versions')
      .values({
        id: randomUUID(),
        graph_id: graph.id,
        version: oldVersion,
        source_revision: ciPublished.revision + 1,
        definition_json: oldDefinition,
        created_by: author.id,
        created_at: Date.now(),
      })
      .execute();
    await db
      .updateTable('execution_graphs')
      .set({ draft_json: oldDefinition, published_version: oldVersion })
      .where('id', '=', graph.id)
      .execute();
    const historical = (await api.get(`${path}/versions/${oldVersion}`).expect(200)).body.data;
    assert.equal(historical.definition.flows[0].serviceId, service.id);
    assert.equal(historical.definition.flows[0].nodes[1].message, '原配置');
    const delivery = (await api.get(`${root}/delivery-flows`).expect(200)).body.data;
    assert.deepEqual(
      delivery.find(({ projectId }: { projectId: string }) => projectId === project.id).flows,
      [],
    );
    await api
      .post(`${path}/publication-impact`)
      .send({ expectedRevision: ciPublished.revision })
      .expect(400);
    await api.post(`${path}/publish`).send({ expectedRevision: ciPublished.revision }).expect(400);
    await api
      .post(`${path}/versions/${oldVersion}/restore`)
      .send({ expectedRevision: ciPublished.revision })
      .expect(400);
    await api.post(`${path}/flows/old-start/preview`).send({ version: oldVersion }).expect(409);
    await api
      .post(`${path}/flows/${ci.endpoints[0]!.startId}/preview`)
      .send({ version: oldVersion })
      .expect(409);
    await api
      .post(`${path}/flows/old-start/run`)
      .send({
        version: oldVersion,
        expectedConfigurationHash: 'a'.repeat(64),
        idempotencyKey: 'old',
      })
      .expect(409);
    await api
      .post(`${path}/flows/old-start/run-defaults`)
      .send({ version: oldVersion, idempotencyKey: 'old-defaults' })
      .expect(409);
    await api
      .post(`${path}/triggers`)
      .send({ kind: 'API', name: '旧触发器', flowId: 'old-start', enabled: true })
      .expect(409);
    await api
      .post(`${path}/triggers`)
      .send({ kind: 'API', name: '旧触发器草稿', flowId: 'old-start', enabled: false })
      .expect(400);
    await db
      .updateTable('execution_graphs')
      .set({ draft_json: graph.draft_json, published_version: graph.published_version })
      .where('id', '=', graph.id)
      .execute();

    const audit = app.get(AuditService);
    const record = audit.record;
    audit.record = async (...args) => {
      if (args[1] === 'project.create') throw new Error('fixture transaction rollback');
      return record.apply(audit, args);
    };
    try {
      await createProject('template-rollback').expect(500);
    } finally {
      audit.record = record;
    }
    assert.equal(
      await db
        .selectFrom('projects')
        .select('id')
        .where('slug', '=', 'template-rollback')
        .executeTakeFirst(),
      undefined,
    );
    const graphs = await db.selectFrom('execution_graphs').select('project_id').execute();
    assert.deepEqual(
      new Set(graphs.map((graph) => graph.project_id)),
      new Set([project.id, setupProject.id]),
    );
    const other = (await createProject('other-template-project').expect(201)).body.data;
    const catalogUrl = `${root}/delivery-flows`;
    const global = (await api.get(catalogUrl).expect(200)).body.data;
    assert.deepEqual(
      new Set(global.map((row: { projectId: string }) => row.projectId)),
      new Set([project.id, setupProject.id, other.id]),
    );
    assert.deepEqual(
      await projectCatalog(),
      global.find((row: { projectId: string }) => row.projectId === project.id),
    );
    await api.get(catalogUrl).query({ projectId: 'invalid' }).expect(400);
    const bulk = (
      await api
        .get(catalogUrl)
        .query({ projectIds: [project.id, other.id, other.id].join(',') })
        .expect(200)
    ).body.data;
    assert.deepEqual(
      bulk,
      global.filter((row: { projectId: string }) => [project.id, other.id].includes(row.projectId)),
    );
    for (const query of [
      { projectIds: '' },
      { projectIds: other.id + ',bad' },
      { projectIds: Array(51).fill(other.id).join(',') },
      { projectIds: other.id, projectId: project.id },
    ])
      await api.get(catalogUrl).query(query).expect(400);
    await api.delete(`${root}/projects/${project.id}`).expect(200);
    assert.deepEqual(
      (await api.get(catalogUrl).query({ projectId: project.id }).expect(200)).body.data,
      [],
    );
    await api.post(expand).send(payload).expect(404);
  } finally {
    await app.close();
    await rm(dir, { force: true, recursive: true });
  }
}

test('SQLite flow templates seed drafts and expand independently without writes', () =>
  checkTemplates());
test(
  'PostgreSQL flow templates seed drafts and expand independently without writes',
  { skip: !process.env.VEYOPS_TEST_POSTGRES_URL },
  () => withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL!, checkTemplates),
);
