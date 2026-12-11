import 'reflect-metadata';
import assert from 'node:assert/strict';
import { createHash, randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { ConflictException } from '@nestjs/common';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import type { GraphCanvas } from '../modules/execution-graphs/execution-graph-definition';
import type { PipelineSnapshot } from '../modules/pipelines/pipeline.types';
import { flowTarget } from './helpers/flow-target';

test('upstream fanout pins one receipt, checks each server, and queues all targets once', async (t) => {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-upstream-fanout-'));
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(directory, 'test.db'),
    DATA_DIR: directory,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    WORKER_ENABLED: 'false',
    VEYOPS_AUTO_DELIVERY_TRIGGERS: 'UPSTREAM,CRON',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { ArtifactPhysicalService } =
    await import('../modules/artifacts/artifact-physical.service.js');
  const { GraphTriggersService } =
    await import('../modules/execution-graphs/graph-triggers.service.js');
  const { SimplifiedFlowRunService } =
    await import('../modules/execution-graphs/simplified-flow-run.service.js');
  const { deliveryExecutionProfile, graphDeliveryEnvironment, storeDeliveryProfile } =
    await import('../modules/pipelines/delivery-execution-profile.js');
  const { PipelineDefinitionDto } = await import('../modules/pipelines/pipeline.dto.js');
  const { unversionedArtifactRepository, unversionedArtifactCommit } =
    await import('../modules/execution-graphs/graph-workspace.js');
  const app = (
    await Test.createTestingModule({ imports: [AppModule] }).compile()
  ).createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    await app.init();
    const api = request.agent(app.getHttpServer());
    const root = '/api/v1';
    const post = async (path: string, body: object) =>
      (
        await api
          .post(root + path)
          .send(body)
          .expect(201)
      ).body.data;
    await post('/auth/login', { username: 'root', password });
    const project = await post('/projects', { name: 'Pinned fanout', slug: 'pinned-fanout' });
    const projectPath = '/projects/' + project.id;
    const service = await post(projectPath + '/services', { name: 'Fixture', slug: 'fixture' });
    const graphPath = projectPath + '/execution-graph';
    const triggersPath = graphPath + '/triggers';
    const a = await flowTarget(api);
    const b = await flowTarget(api, true, '127.0.0.2');
    const c = await flowTarget(api, false, '127.0.0.3');
    const asset = await post(projectPath + '/artifact-definitions', {
      name: 'Site output',
      slug: 'site-output',
      kind: 'DIRECTORY',
      relativePath: 'dist',
      serviceIds: [service.id],
    });
    const canvas: GraphCanvas = {
      model: 'FLOW_V2',
      nodes: [
        { id: 'build', name: 'Build', type: 'START', start: { execution: { serverId: a } } },
        { id: 'build-log', name: 'Build result', type: 'SHELL', shell: { command: 'mkdir dist' } },
        {
          id: 'build-end',
          name: 'Build end',
          type: 'END',
          finish: { artifacts: [{ artifactDefinitionId: asset.id }] },
        },
        {
          id: 'deploy',
          name: 'Deploy',
          type: 'START',
          start: {
            execution: { serverIds: [b, c] },
            release: { serviceId: service.id },
            artifacts: [{ key: 'DIST', source: 'UPSTREAM', artifactDefinitionId: asset.id }],
          },
        },
        {
          id: 'release',
          name: 'Publish files',
          type: 'SHELL',
          shell: { command: 'test -d "$VEYOPS_ARTIFACT_DIST"' },
        },
        { id: 'deploy-end', name: 'Deploy end', type: 'END' },
      ],
      edges: [
        { from: 'build', to: 'build-log' },
        { from: 'build-log', to: 'build-end' },
        { from: 'deploy', to: 'release' },
        { from: 'release', to: 'deploy-end' },
      ],
      endpoints: [
        { startId: 'build', endId: 'build-end' },
        { startId: 'deploy', endId: 'deploy-end' },
      ],
      templates: [],
    };
    const draft = (await api.get(root + graphPath).expect(200)).body.data;
    const saved = (
      await api
        .put(root + graphPath + '/draft')
        .send({ expectedRevision: draft.revision, definition: { canvas } })
        .expect(200)
    ).body.data;
    const { publishedVersion: version } = await post(graphPath + '/publish', {
      expectedRevision: saved.revision,
    });
    const rule = {
      name: 'Publish after build',
      flowId: 'deploy',
      version,
      enabled: true,
      kind: 'UPSTREAM',
      upstreamFlowId: 'build',
      upstreamStatus: 'SUCCESS',
    };
    const preflight = async () =>
      (
        await api
          .post(root + triggersPath + '/preflight')
          .send(rule)
          .expect(200)
      ).body.data;
    const authorizeC = (enabled: boolean) =>
      api
        .patch(root + '/servers/' + c + '/automatic-execution')
        .send({ enabled })
        .expect(200);
    const blocked = await preflight();
    assert.equal(blocked.eligible, false);
    assert.match(blocked.issue.message, /127\.0\.0\.3.*自动执行授权/);
    await authorizeC(true);
    assert.equal((await preflight()).eligible, true);
    const { id: triggerId } = await post(triggersPath, rule);

    const database = app.get(DatabaseService).db;
    const physical = app.get(ArtifactPhysicalService);
    t.mock.method(physical, 'verify', async () => ({ status: 'AVAILABLE' as const }));
    t.mock.method(physical, 'verifyPathSelection', async () => {});
    const definition = Object.assign(new PipelineDefinitionDto(), {
      repositoryId: unversionedArtifactRepository,
      buildLocation: 'TARGET' as const,
      artifactType: 'FILE' as const,
    });
    const commit = unversionedArtifactCommit;
    const environmentId = graphDeliveryEnvironment(project.id).id;
    async function buildWithArtifact(
      name = 'workspace',
      producerServiceId = service.id,
      artifactDefinitionId: string | null = asset.id,
    ) {
      const endpoint = graphPath + '/flows/build';
      const preview = await post(endpoint + '/preview', { version });
      const { id: runId } = await post(endpoint + '/run', {
        version,
        expectedConfigurationHash: preview.configurationHash,
        expectedPlanSections: preview.planSections,
        idempotencyKey: randomUUID(),
      });
      const time = Date.now();
      await database
        .updateTable('execution_flow_runs')
        .set({ status: 'SUCCESS', finished_at: time })
        .where('id', '=', runId)
        .execute();
      const { created_by: userId } = await database
        .selectFrom('execution_flow_runs')
        .select('created_by')
        .where('id', '=', runId)
        .where('status', '=', 'SUCCESS')
        .executeTakeFirstOrThrow();
      const id = randomUUID();
      const taskId = randomUUID();
      const buildId = randomUUID();
      const path = `/fixture/workspace/${runId}`;
      const profile = await deliveryExecutionProfile(
        project.id,
        producerServiceId,
        runId,
        version,
        'Fixture artifact',
        definition,
        [],
      );
      await database.transaction().execute(async (tx) => {
        await storeDeliveryProfile(tx, profile, userId);
        await tx
          .insertInto('tasks')
          .values({
            id: taskId,
            task_type: 'PIPELINE',
            status: 'SUCCESS',
            name: 'Snapshot',
            created_by: userId,
            payload_json: JSON.stringify({ pipeline: { definition, mode: 'BUILD_ONLY' } }),
            created_at: time,
            updated_at: time,
          })
          .execute();
        await tx
          .insertInto('task_targets')
          .values({
            id: randomUUID(),
            task_id: taskId,
            server_id: a,
            server_name_snapshot: 'Source A',
            host_snapshot: '127.0.0.1',
            status: 'SUCCESS',
          })
          .execute();
        await tx
          .insertInto('pipeline_runs')
          .values({
            id: buildId,
            task_id: taskId,
            pipeline_id: profile.id,
            pipeline_version_id: profile.versionId,
            project_id: project.id,
            service_id: producerServiceId,
            environment_id: environmentId,
            git_ref: commit,
            commit_sha: commit,
            build_location_snapshot: 'TARGET',
            artifact_type_snapshot: 'FILE',
            created_at: time,
          })
          .execute();
        await tx
          .insertInto('artifacts')
          .values({
            id,
            pipeline_run_id: buildId,
            project_id: project.id,
            service_id: producerServiceId,
            artifact_definition_id: artifactDefinitionId,
            graph_run_id: runId,
            artifact_type: 'FILE',
            artifact_name: name,
            artifact_kind: 'DIRECTORY',
            storage_type: 'REMOTE_FILE',
            storage_key: path,
            server_id: a,
            verification_status: 'AVAILABLE',
            physical_json: JSON.stringify({
              location: 'SERVER_PATH',
              kind: 'DIRECTORY',
              owner: 'MANAGED',
              serverId: a,
              path,
            }),
            created_at: time,
          })
          .execute();
      });
      return { runId, artifactId: id };
    }
    const store = app.get(GraphTriggersService);
    const events = async () =>
      (await api.get(root + triggersPath + '/' + triggerId + '/events').expect(200)).body.data;
    const eventFor = async (id: string) =>
      (await events()).find(({ eventId }: { eventId: string }) => eventId === id);
    const downstream = () =>
      database
        .selectFrom('execution_flow_runs')
        .select('id')
        .where('project_id', '=', project.id)
        .where('flow_id', '=', 'deploy')
        .execute();

    const unavailable = await buildWithArtifact('unexpected-name', service.id, null);
    await store.tick();
    assert.equal((await eventFor(unavailable.runId)).status, 'REJECTED');
    assert.equal((await downstream()).length, 0);

    const forbidden = await buildWithArtifact();
    await authorizeC(false);
    await store.tick();
    const denied = await eventFor(forbidden.runId);
    assert.equal(denied.status, 'REJECTED');
    assert.match(denied.error, /127\.0\.0\.3.*自动执行授权/);
    assert.equal((await downstream()).length, 0);
    await authorizeC(true);

    const contested = await buildWithArtifact();
    const planner = app.get(SimplifiedFlowRunService);
    const confirm = planner.confirm.bind(planner);
    const race = t.mock.method(planner, 'confirm', async (...args: Parameters<typeof confirm>) => {
      const placement = args[1].placement;
      if (placement.location === 'TARGET' && placement.target.id === [b, c].sort().at(-1))
        throw new ConflictException('Target changed during confirmation');
      return confirm(...args);
    });
    try {
      await store.tick();
      const rejected = await eventFor(contested.runId);
      assert.equal(rejected.status, 'REJECTED');
      assert.match(rejected.error, /Target changed during confirmation/);
      assert.equal((await downstream()).length, 0);
    } finally {
      race.mock.restore();
    }

    const upstream = await buildWithArtifact();
    await Promise.all([store.tick(), store.tick()]);
    await store.tick();
    const event = await eventFor(upstream.runId);
    assert.equal(event.status, 'QUEUED');
    assert.equal(event.runs.length, 2);
    assert.deepEqual(
      event.runs.map(({ serverId }: { serverId: string }) => serverId).sort(),
      [b, c].sort(),
    );
    assert.ok(event.runs.some(({ runId }: { runId: string }) => runId === event.runId));
    assert.equal((await downstream()).length, 2);
    assert.equal((await events()).length, 4);
    for (const { runId, serverId } of event.runs) {
      const run = (await api.get(root + graphPath + '/runs/' + runId).expect(200)).body.data;
      assert.equal(run.triggerType, 'UPSTREAM');
      assert.equal(run.trigger.upstreamRunId, upstream.runId);
      assert.equal(run.simplified.artifactInputs[0].artifactId, upstream.artifactId);
      assert.equal(run.simplified.serverId, serverId);
    }
    await t.test(
      'historical event membership and upstream authority survive targeted retries',
      async () => {
        const { restoreUpstreamReleaseBatches } =
          await import('../core/database/release-batch-migration.js');
        const path = graphPath + '/batches/' + event.runId;
        await database.deleteFrom('release_batches').where('id', '=', event.runId).execute();
        await database.transaction().execute(restoreUpstreamReleaseBatches);
        await database.transaction().execute(restoreUpstreamReleaseBatches);
        const restored = (await api.get(root + path).expect(200)).body.data;
        assert.deepEqual(
          restored.members.map((m: { id: string }) => m.id).sort(),
          event.runs.map((r: { runId: string }) => r.runId).sort(),
        );
        const failed = event.runs.find((m: { serverId: string }) => m.serverId === c)
          .runId as string;
        await database
          .updateTable('execution_flow_runs')
          .set({ status: 'FAILED' })
          .where('id', '=', failed)
          .execute();
        const op = request.agent(app.getHttpServer());
        const temporary = randomBytes(20).toString('hex');
        const login = { username: 'fanout-operator', password: temporary };
        const operator = await post('/users', { ...login, role: 'OPERATOR' });
        const updated = randomBytes(20).toString('hex');
        await op
          .post(root + '/auth/login')
          .send(login)
          .expect(201);
        await op
          .post(root + '/auth/change-password')
          .send({ currentPassword: temporary, newPassword: updated })
          .expect(200);
        await op
          .post(root + '/auth/login')
          .send({ ...login, password: updated })
          .expect(201);
        const retryPath = root + path + '/members/' + failed;
        const preflight = async () =>
          (
            await op
              .post(retryPath + '/preview-retry')
              .send({})
              .expect(201)
          ).body.data.configurationHash;
        const expectedConfigurationHash = await preflight();
        await authorizeC(false);
        const deniedRetry = await op.post(retryPath + '/retry').send({ expectedConfigurationHash });
        assert.ok([403, 409].includes(deniedRetry.status));
        await authorizeC(true);
        const accepted = (
          await op
            .post(retryPath + '/retry')
            .send({ expectedConfigurationHash: await preflight() })
            .expect(201)
        ).body.data;
        const attempt = await database
          .selectFrom('execution_flow_runs')
          .select(['created_by', 'trigger_type', 'inputs_json'])
          .where('id', '=', accepted.runId)
          .executeTakeFirstOrThrow();
        assert.equal(attempt.created_by, operator.id);
        assert.equal(attempt.trigger_type, 'UPSTREAM');
        const snapshot = JSON.parse(attempt.inputs_json);
        assert.equal(snapshot.trigger.upstreamRunId, upstream.runId);
        assert.equal(snapshot.automation.ruleId, triggerId);
        assert.notEqual(snapshot.automation.ruleOwnerId, operator.id);
        assert.equal(snapshot.simplified.artifactInputs[0].artifactId, upstream.artifactId);
        await database
          .updateTable('execution_flow_runs')
          .set({ status: 'FAILED' })
          .where('id', '=', accepted.runId)
          .execute();
        await op
          .post(root + path + '/members/' + accepted.runId + '/preview-retry')
          .send({})
          .expect(201);
        const current = (await api.get(root + path).expect(200)).body.data;
        assert.equal(current.members.length, 3);
        assert.equal(
          current.members.filter((m: { serverId: string }) => m.serverId === b).length,
          1,
        );
      },
    );
    await t.test('Compose archives pin exact file bytes from the same run', async () => {
      const { ArtifactsService } = await import('../modules/artifacts/artifacts.service.js');
      const artifacts = app.get(ArtifactsService);
      const compose = await post(projectPath + '/artifact-definitions', {
        name: 'Compose 配置',
        slug: 'compose',
        kind: 'FILE',
        relativePath: './docker-compose.yml',
        serviceIds: [service.id],
      });
      const yaml = 'services:\n  app:\n    image: ${VEYOPS_IMAGE}\n';
      const sha = createHash('sha256').update(yaml).digest('hex');
      async function snapshot(receipt: {
        runId: string;
        artifactId: string;
      }): Promise<PipelineSnapshot> {
        const { pipeline_run_id: runId } = await database
          .selectFrom('artifacts')
          .select('pipeline_run_id')
          .where('id', '=', receipt.artifactId)
          .executeTakeFirstOrThrow();
        assert.ok(runId);
        const pipeline = await database
          .selectFrom('pipeline_runs')
          .select(['pipeline_id', 'pipeline_version_id'])
          .where('id', '=', runId)
          .executeTakeFirstOrThrow();
        assert.ok(pipeline.pipeline_id && pipeline.pipeline_version_id);
        return {
          graph: { runId: receipt.runId, nodeRunId: randomUUID() },
          runId,
          pipelineId: pipeline.pipeline_id,
          pipelineVersionId: pipeline.pipeline_version_id,
          projectId: project.id,
          serviceId: service.id,
          environmentId,
          commitSha: commit,
          repository: { url: '', credentialId: null },
          definition,
          variables: {},
          secretVariables: {},
        };
      }
      const producer = await snapshot(upstream);
      const receipt = await artifacts.create(
        producer,
        {
          name: compose.slug,
          artifactDefinitionId: compose.id,
          kind: 'FILE',
          serverId: a,
          checksum: sha,
          sizeBytes: Buffer.byteLength(yaml),
          storageKey: '/fixture/artifact/docker-compose.yml',
          physical: { location: 'SERVER_PATH', kind: 'FILE', owner: 'MANAGED', serverId: a },
        },
        'path:' + compose.id,
      );
      const image = {
        name: 'example/web',
        kind: 'DOCKER_IMAGE',
        storageType: 'REGISTRY_IMAGE',
        storageKey: 'registry.example.test/example/web@sha256:' + 'a'.repeat(64),
        composeArtifactId: receipt.id,
        composeYaml: yaml,
      } as const;
      await assert.rejects(
        artifacts.create(await snapshot(contested), image, 'web'),
        /文件版本不一致/,
      );
      await assert.rejects(
        artifacts.create(producer, { ...image, composeYaml: yaml.replace('app', 'api') }, 'web'),
        /文件版本不一致/,
      );
      const saved = await artifacts.create(producer, image, 'web');
      assert.equal((await artifacts.create(producer, image, 'web')).id, saved.id);
      await api
        .patch(root + projectPath + '/artifact-definitions/' + compose.id)
        .send({ name: '对外发布清单' })
        .expect(200);
      const renamed = (
        await api.get(root + '/artifacts/' + receipt.id).expect(200)
      ).body.data.instances.find(({ id }: { id: string }) => id === receipt.id);
      assert.equal(renamed.artifactDefinitionId, compose.id);
      assert.equal(renamed.slug, compose.slug);
      assert.equal(renamed.name, compose.slug);
      assert.equal(renamed.displayName, '对外发布清单');
      const detail = (await api.get(root + '/artifacts/' + saved.id).expect(200)).body.data;
      const instance = detail.instances.find(({ id }: { id: string }) => id === saved.id);
      assert.equal(instance.composeTemplate.artifactId, receipt.id);
      assert.equal(instance.composeTemplate.checksum, sha);
      const source = await database
        .selectFrom('artifacts')
        .selectAll()
        .where('id', '=', saved.id)
        .executeTakeFirstOrThrow();
      const alternate = await post(projectPath + '/services', {
        name: 'Other Compose consumer',
        slug: 'other-compose-consumer',
      });
      await assert.rejects(
        artifacts.assertArchivedComposeScope(database, project.id, alternate.id, source),
        /未关联当前服务/,
      );
      await database
        .updateTable('artifacts')
        .set({ pruned_at: Date.now(), lifecycle_state: 'DELETED' })
        .where('id', '=', receipt.id)
        .execute();
      await artifacts.assertArchivedComposeScope(database, project.id, service.id, source);
    });
    await t.test('named versions are selectable by associated services only', async () => {
      const { PipelinesService } = await import('../modules/pipelines/pipelines.service.js');
      const planner = app.get(PipelinesService);
      const producer = await post(projectPath + '/services', {
        name: 'Producer',
        slug: 'producer',
      });
      const other = await post(projectPath + '/services', {
        name: 'Other consumer',
        slug: 'other-consumer',
      });
      const outsider = await post('/projects', { name: 'Other project', slug: 'other-project' });
      const unrelated = await post('/projects/' + outsider.id + '/services', {
        name: 'Unrelated',
        slug: 'unrelated',
      });
      const definitions = projectPath + '/artifact-definitions';
      const named = await post(definitions, {
        name: 'Shared workspace',
        slug: 'shared-workspace',
        kind: 'DIRECTORY',
        serviceIds: [service.id, other.id],
      });
      const publicNamed = await post(definitions, {
        name: 'Project workspace',
        slug: 'project-workspace',
        kind: 'DIRECTORY',
      });
      const linked = await buildWithArtifact(named.slug, producer.id, named.id);
      const projectWide = await buildWithArtifact(publicNamed.slug, producer.id, publicNamed.id);
      const plan = (serviceId: string, selectedId: string, versionId: string) =>
        planner.deliveryArtifactBuild(
          project.id,
          serviceId,
          environmentId,
          [versionId],
          undefined,
          selectedId,
        );
      assert.equal((await plan(service.id, named.id, linked.artifactId)).commitSha, commit);
      assert.equal((await plan(other.id, named.id, linked.artifactId)).commitSha, commit);
      await assert.rejects(plan(producer.id, named.id, linked.artifactId));
      await assert.rejects(plan(service.id, publicNamed.id, linked.artifactId));
      await assert.rejects(plan(unrelated.id, publicNamed.id, projectWide.artifactId));
      assert.equal(
        (await plan(producer.id, publicNamed.id, projectWide.artifactId)).commitSha,
        commit,
      );
      const versions = async (serviceId: string) =>
        (
          await api
            .get(root + '/artifacts')
            .query({ projectId: project.id, serviceId, artifactDefinitionId: named.id })
            .expect(200)
        ).body.data;
      assert.deepEqual(await versions(producer.id), []);
      const [version] = await versions(other.id);
      assert.equal(version.id, linked.artifactId);
      assert.equal(version.artifactDefinitionId, named.id);
      await api
        .patch(root + definitions + '/' + named.id)
        .send({ serviceIds: [service.id] })
        .expect(200);
      await assert.rejects(plan(other.id, named.id, linked.artifactId));
      assert.deepEqual(await versions(other.id), []);

      const proposed = structuredClone(canvas);
      proposed.nodes.find(({ id }) => id === 'deploy')!.start!.artifacts![0]!.artifactDefinitionId =
        named.id;
      const saveCandidate = async () => {
        const graph = (await api.get(root + graphPath).expect(200)).body.data;
        return (
          await api
            .put(root + graphPath + '/draft')
            .send({ expectedRevision: graph.revision, definition: { canvas: proposed } })
            .expect(200)
        ).body.data.revision;
      };
      const rejected = await api
        .post(root + graphPath + '/publish')
        .send({ expectedRevision: await saveCandidate() });
      assert.equal(rejected.status, 400);
      assert.match(JSON.stringify(rejected.body), /上游执行流的结束节点没有登记/);
      proposed.nodes.find(({ id }) => id === 'build-end')!.finish = {
        artifacts: [{ artifactDefinitionId: named.id }],
      };
      await post(graphPath + '/publish', { expectedRevision: await saveCandidate() });
    });
  } finally {
    await app.close();
    await rm(directory, { recursive: true, force: true });
  }
});
