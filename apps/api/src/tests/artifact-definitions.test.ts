import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { Migrator, sql } from 'kysely';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import { hashPassword } from '../modules/auth/auth-password';
import type { GraphCanvas } from '../modules/execution-graphs/execution-graph-definition';
import { withIsolatedPostgres } from './helpers/isolated-postgres';

async function checkArtifactDefinitions(databaseUrl?: string) {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-artifact-definitions-'));
  Object.assign(process.env, {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    ...(databaseUrl && { DATABASE_URL: databaseUrl }),
    DATABASE_PATH: join(directory, 'definitions.db'),
    DATA_DIR: directory,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
    ADMIN_PASSWORD: 'artifact-definitions-fixture',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { assertArtifactDefinitionService } =
    await import('../modules/artifacts/artifact-definitions.service.js');
  const fixture = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = fixture.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    const db = app.get(DatabaseService).db;
    const { migrationProvider } = await import('../core/database/migrations.js');
    const migrationTableSchema = databaseUrl
      ? (await sql<{ name: string }>`select current_schema() as name`.execute(db)).rows[0]!.name
      : undefined;
    const { error } = await new Migrator({
      db,
      provider: migrationProvider,
      migrationTableSchema,
    }).migrateTo('052_artifact_definition_paths');
    if (error) throw error;
    const previous = {
      projectId: randomUUID(),
      ownerId: randomUUID(),
      serviceId: randomUUID(),
      artifactId: randomUUID(),
    };
    const now = Date.now();
    await db
      .insertInto('users')
      .values({
        id: previous.ownerId,
        username: 'root',
        password_hash: await hashPassword(process.env.ADMIN_PASSWORD!),
        role: 'ADMIN',
        created_at: now,
        updated_at: now,
      })
      .execute();
    await db
      .insertInto('projects')
      .values({
        id: previous.projectId,
        name: 'Legacy project',
        slug: 'legacy-project',
        created_by: previous.ownerId,
        created_at: now,
        updated_at: now,
      })
      .execute();
    await db
      .insertInto('services')
      .values({
        id: previous.serviceId,
        project_id: previous.projectId,
        name: 'Legacy service',
        slug: 'legacy-service',
        created_at: now,
        updated_at: now,
      })
      .execute();
    await sql`insert into project_artifact_definitions (id, project_id, name, kind, relative_path, description, created_at, updated_at)
      values (${previous.artifactId}, ${previous.projectId}, '历史目录', 'DIRECTORY', '.', '', ${now}, ${now})`.execute(
      db,
    );
    await db
      .insertInto('project_artifact_definition_services')
      .values({
        artifact_definition_id: previous.artifactId,
        service_id: previous.serviceId,
      })
      .execute();

    await app.init();
    const api = request.agent(app.getHttpServer());
    const base = '/api/v1';
    await api
      .post(base + '/auth/login')
      .send({ username: 'root', password: process.env.ADMIN_PASSWORD })
      .expect(201);
    const migrated = (
      await api
        .get(
          base + '/projects/' + previous.projectId + '/artifact-definitions/' + previous.artifactId,
        )
        .expect(200)
    ).body.data;
    assert.equal(migrated.name, '历史目录');
    assert.equal(migrated.slug, '历史目录');
    assert.equal(migrated.relativePath, '.');
    assert.deepEqual(migrated.serviceIds, [previous.serviceId]);
    const post = async (path: string, body: object) =>
      (
        await api
          .post(base + path)
          .send(body)
          .expect(201)
      ).body.data;
    const project = await post('/projects', {
      name: 'Common deployment',
      slug: 'common-deployment',
    });
    const peer = await post('/projects', { name: 'Separate project', slug: 'separate-project' });
    const services = '/projects/' + project.id + '/services';
    const front = await post(services, { name: 'Frontend', slug: 'frontend' });
    const back = await post(services, { name: 'Backend', slug: 'backend' });
    const extra = await post(services, { name: 'Worker', slug: 'worker' });
    const crossProject = await post('/projects/' + peer.id + '/services', {
      name: 'Other service',
      slug: 'other-service',
    });
    const path = '/projects/' + project.id + '/artifact-definitions';
    const shared = await post(path, {
      name: '  前后端快照  ',
      slug: 'shared-snapshot',
      kind: 'DIRECTORY',
      serviceIds: [front.id, back.id],
    });
    assert.equal(shared.name, '前后端快照');
    assert.equal(shared.slug, 'shared-snapshot');
    assert.equal(shared.relativePath, '.');
    assert.deepEqual(shared.serviceIds, [front.id, back.id].sort());
    const sharedPath = base + path + '/' + shared.id;
    assert.equal((await api.get(sharedPath).expect(200)).body.data.kind, 'DIRECTORY');
    await api
      .post(base + path)
      .send({
        name: '另一个显示名称',
        slug: shared.slug,
        kind: 'FILE',
        relativePath: './compose.yml',
      })
      .expect(409);
    const sameName = await post(path, {
      name: shared.name,
      slug: 'second-snapshot',
      kind: 'DIRECTORY',
    });
    assert.notEqual(shared.id, sameName.id);
    await api
      .post(base + path)
      .send({
        name: '跨项目引用',
        slug: 'cross-project',
        kind: 'FILE',
        relativePath: './compose.yml',
        serviceIds: [crossProject.id],
      })
      .expect(400);
    await api
      .post(base + path)
      .send({ name: '无效镜像', slug: 'invalid@sha256:abcdef', kind: 'DOCKER_IMAGE' })
      .expect(400);
    await api.get(base + '/projects/' + peer.id + '/artifact-definitions/' + shared.id).expect(404);

    await assertArtifactDefinitionService(db, project.id, shared.id, front.id);
    await assertArtifactDefinitionService(db, project.id, shared.id, back.id);
    await assert.rejects(
      assertArtifactDefinitionService(db, project.id, shared.id, extra.id),
      /未关联此项目服务/,
    );
    await assert.rejects(
      assertArtifactDefinitionService(db, project.id, shared.id, crossProject.id),
      /项目服务已归档或不存在/,
    );

    const projectArtifact = await post(path, {
      name: '前端镜像',
      slug: 'Demo/Web',
      kind: 'DOCKER_IMAGE',
    });
    assert.equal(projectArtifact.name, '前端镜像');
    assert.equal(projectArtifact.slug, 'demo/web');
    assert.equal(projectArtifact.relativePath, null);
    assert.deepEqual(projectArtifact.serviceIds, []);
    const compose = await post(path, {
      name: 'Compose',
      slug: 'compose',
      kind: 'FILE',
      relativePath: './docker-compose.yml',
    });
    assert.equal(compose.relativePath, 'docker-compose.yml');
    const composePath = base + path + '/' + compose.id;
    for (const invalid of [
      '.',
      '../docker-compose.yml',
      '/tmp/docker-compose.yml',
      '.git/config',
      'repo/.env.production',
    ])
      await api.patch(composePath).send({ relativePath: invalid }).expect(400);
    await api
      .post(base + path)
      .send({ name: 'Unspecified file', slug: 'unspecified', kind: 'FILE' })
      .expect(400);
    await api
      .patch(base + path + '/' + projectArtifact.id)
      .send({ relativePath: 'image' })
      .expect(400);
    const updatedPath = (
      await api.patch(composePath).send({ relativePath: './dist/compose.yaml' }).expect(200)
    ).body.data.relativePath;
    assert.equal(updatedPath, 'dist/compose.yaml');
    const serviceLink = base + services + '/' + front.id + '/artifact-definitions';
    const serviceAssociations = (
      await api
        .put(serviceLink)
        .send({ artifactDefinitionIds: [compose.id, shared.id] })
        .expect(200)
    ).body.data.artifactDefinitionIds;
    assert.deepEqual(serviceAssociations, [compose.id, shared.id]);
    await api
      .put(serviceLink)
      .send({ artifactDefinitionIds: [compose.id] })
      .expect(200);
    assert.deepEqual((await api.get(sharedPath).expect(200)).body.data.serviceIds, [back.id]);
    await api
      .put(serviceLink)
      .send({ artifactDefinitionIds: [compose.id, shared.id] })
      .expect(200);
    await api
      .put(base + services + '/' + crossProject.id + '/artifact-definitions')
      .send({ artifactDefinitionIds: [compose.id] })
      .expect(404);
    await assertArtifactDefinitionService(db, project.id, projectArtifact.id, extra.id);
    await api
      .patch(sharedPath)
      .send({ serviceIds: [front.id, crossProject.id] })
      .expect(400);
    assert.deepEqual(
      (await api.get(sharedPath).expect(200)).body.data.serviceIds,
      shared.serviceIds,
    );
    const renamed = (await api.patch(sharedPath).send({ name: '同项目工作区' }).expect(200)).body
      .data;
    assert.equal(renamed.name, '同项目工作区');
    assert.equal(renamed.slug, shared.slug);
    await api.patch(sharedPath).send({ slug: 'new-slug' }).expect(400);

    await api.delete(base + services + '/' + back.id).expect(200);
    const list = (await api.get(base + path).expect(200)).body.data;
    assert.deepEqual(
      list.find(({ id }: { id: string }) => id === shared.id).serviceIds,
      shared.serviceIds,
    );
    await assert.rejects(
      assertArtifactDefinitionService(db, project.id, shared.id, back.id),
      /项目服务已归档或不存在/,
    );
    await assert.rejects(
      assertArtifactDefinitionService(db, project.id, shared.id, extra.id),
      /未关联此项目服务/,
    );
    const withoutBack = await post(path, {
      name: '其他产物',
      slug: 'other-artifact',
      kind: 'DIRECTORY',
    });
    await api
      .patch(base + path + '/' + withoutBack.id)
      .send({ serviceIds: [back.id] })
      .expect(400);
    await api.patch(sharedPath).send({ serviceIds: shared.serviceIds }).expect(200);
    const updated = (
      await api.patch(sharedPath).send({ serviceIds: [], description: '  项目共用  ' }).expect(200)
    ).body.data;
    assert.equal(updated.description, '项目共用');
    assert.deepEqual(updated.serviceIds, []);
    await assertArtifactDefinitionService(db, project.id, shared.id, extra.id);

    const graph = '/projects/' + project.id + '/execution-graph';
    const template = graph + '/draft/templates/expand';
    const expansion = { templateId: 'MINIMAL_CI_CD', artifactType: 'DIRECTORY' };
    const named = await post(path, {
      name: '仅前端发布目录',
      slug: 'frontend-release',
      kind: 'DIRECTORY',
      serviceIds: [front.id],
    });
    const foreign = await post('/projects/' + peer.id + '/artifact-definitions', {
      name: '另一项目目录',
      slug: shared.slug,
      kind: 'DIRECTORY',
    });
    await api
      .post(base + template)
      .send({ ...expansion, artifactDefinitionId: projectArtifact.id })
      .expect(400);
    await api
      .post(base + template)
      .send({ ...expansion, artifactDefinitionId: foreign.id })
      .expect(404);
    const docker = (await post(template, {
      templateId: 'MINIMAL_CI_CD',
      artifactType: 'DOCKER_IMAGE',
      artifactDefinitionId: projectArtifact.id,
    })) as { canvas: GraphCanvas };
    assert.ok(
      docker.canvas.nodes
        .filter(({ type }) => type === 'END')
        .flatMap(({ finish }) => finish?.images ?? [])
        .every(
          ({ name, artifactDefinitionId }) =>
            name === projectArtifact.slug && artifactDefinitionId === projectArtifact.id,
        ),
    );

    const serviceEditorPath = base + services + '/' + extra.id;
    const title = 'Worker revision 2';
    await api
      .patch(serviceEditorPath)
      .send({ expectedRevision: extra.revision, name: title, artifactDefinitionIds: [foreign.id] })
      .expect(400);
    const preserved = (await api.get(serviceEditorPath).expect(200)).body.data;
    assert.equal(preserved.name, extra.name);
    assert.equal(preserved.revision, extra.revision);
    const edited = (
      await api
        .patch(serviceEditorPath)
        .send({
          expectedRevision: extra.revision,
          name: title,
          artifactDefinitionIds: [compose.id],
        })
        .expect(200)
    ).body.data;
    assert.equal(edited.name, title);
    assert.ok((await api.get(composePath).expect(200)).body.data.serviceIds.includes(extra.id));
    const created = await post(services, {
      name: 'With an artifact',
      slug: 'with-an-artifact',
      artifactDefinitionIds: [compose.id],
    });
    assert.ok((await api.get(composePath).expect(200)).body.data.serviceIds.includes(created.id));
    await api
      .patch(serviceEditorPath)
      .send({ expectedRevision: edited.revision, artifactDefinitionIds: [] })
      .expect(200);
    assert.ok(!(await api.get(composePath).expect(200)).body.data.serviceIds.includes(extra.id));
    const { canvas } = (await post(template, {
      ...expansion,
      artifactDefinitionId: named.id,
    })) as { canvas: GraphCanvas };
    const releaseOnlyId = canvas.endpoints[2]!.startId;
    const buildExitId = canvas.endpoints[1]!.endId;
    for (const { finish } of canvas.nodes.filter(({ type }) => type === 'END')) {
      assert.deepEqual(finish?.pathArtifactDefinitionIds, [named.id]);
      assert.equal(finish?.workspaceRetention, 'KEEP_ON_FAILURE');
      assert.equal(finish?.workspaceDefinitionId, undefined);
    }
    assert.equal(
      canvas.nodes.find(({ id }) => id === canvas.endpoints[0]!.startId)?.start?.release
        ?.pathArtifactDefinitionId,
      named.id,
    );
    assert.equal(
      canvas.nodes.find(({ id }) => id === releaseOnlyId)?.start?.release?.artifactDefinitionId,
      named.id,
    );
    const repository = await post('/projects/' + project.id + '/repositories', {
      name: 'Template Git',
      cloneUrl: 'https://git.example.test/project.git',
    });
    const credential = await post('/credentials', {
      name: 'Template target password',
      type: 'SSH_PASSWORD',
      secret: { password: 'fixture' },
    });
    const target = await post('/servers', {
      name: 'Template build target',
      host: 'ssh.example.test',
      username: 'fixture',
      port: 22,
      credentialId: credential.id,
      hostKeyFingerprint: 'a'.repeat(64),
    });
    for (const node of canvas.nodes) {
      if (node.start) {
        for (const source of node.start.sources ?? []) source.repositoryId = repository.id;
        node.start.execution = { serverId: target.id };
        node.start.release = { ...node.start.release, serviceId: front.id };
      } else if (node.operation === 'BUILD') {
        node.build = { repoPath: 'project', buildCommand: 'mkdir -p dist' };
      }
    }
    const wrongKind = structuredClone(canvas);
    wrongKind.nodes.find(({ id }) => id === buildExitId)!.finish!.pathArtifactDefinitionIds = [
      projectArtifact.id,
    ];
    const wrongKindIssues = (await post(graph + '/validate', { definition: { canvas: wrongKind } }))
      .issues;
    assert.equal(wrongKindIssues[0].fieldId, 'finish.pathArtifactDefinitionIds.0');
    assert.match(wrongKindIssues[0].message, /类型与该动作不匹配/);
    const wrongService = structuredClone(canvas);
    wrongService.nodes.find(({ id }) => id === releaseOnlyId)!.start!.release!.serviceId = extra.id;
    const wrongServiceIssues = (
      await post(graph + '/validate', { definition: { canvas: wrongService } })
    ).issues;
    assert.equal(wrongServiceIssues[0].fieldId, 'start.release.artifactDefinitionId');
    assert.match(wrongServiceIssues[0].message, /未关联此项目服务/);
    assert.deepEqual((await post(graph + '/validate', { definition: { canvas } })).issues, []);
    const graphDocument = (await api.get(base + graph).expect(200)).body.data;
    const saved = (
      await api
        .put(base + graph + '/draft')
        .send({ expectedRevision: graphDocument.revision, definition: { canvas } })
        .expect(200)
    ).body.data;
    const published = await post(graph + '/publish', { expectedRevision: saved.revision });
    assert.equal(published.publishedVersion, 1);
    const version = (await api.get(base + graph + '/versions/1').expect(200)).body.data;
    assert.deepEqual(
      version.definition.canvas.nodes.find(({ id }: { id: string }) => id === buildExitId).finish
        .pathArtifactDefinitionIds,
      [named.id],
    );
  } finally {
    await app.close();
    await rm(directory, { recursive: true, force: true });
  }
}

test('SQLite artifact definitions safely share one reference across project services', async () => {
  await checkArtifactDefinitions();
});

test(
  'PostgreSQL artifact definitions safely share one reference across project services',
  { skip: !process.env.VEYOPS_TEST_POSTGRES_URL },
  async () => {
    await withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL!, checkArtifactDefinitions);
  },
);
