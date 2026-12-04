import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { Test } from '@nestjs/testing';
import request from 'supertest';

type Hit = {
  kind: string;
  id: string;
  name: string;
  identifier: string;
  projectId?: string;
  projectName?: string;
  serverId?: string;
  imageId?: string;
  registryId?: string;
  repository?: string;
  tag?: string;
  after?: string;
};
async function checkSearch(url?: string) {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-search-'));
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: join(dir, 'test.db'),
    DATA_DIR: dir,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: 'search-fixture-password',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { graphUnscopedArtifactServiceSlug } =
    await import('../modules/pipelines/delivery-execution-profile.js');
  const moduleRef = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = moduleRef.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const agent = request.agent(app.getHttpServer());
    const endpoint = '/api/v1/search';
    await agent.get(endpoint).query({ q: 'demo' }).expect(401);
    const db = app.get(DatabaseService).db;
    const root = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const time = { created_at: Date.now(), updated_at: Date.now() };
    await db
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'search-viewer',
        role: 'VIEWER',
        status: 'ACTIVE',
        password_hash: root.password_hash,
        ...time,
      })
      .execute();
    await agent
      .post('/api/v1/auth/login')
      .send({ username: 'search-viewer', password: 'search-fixture-password' })
      .expect(201);
    const search = async (q: string, kind?: string): Promise<{ items: Hit[]; hasMore: boolean }> =>
      (
        await agent
          .get(endpoint)
          .query({ q, ...(kind && { kind }) })
          .expect(200)
      ).body.data;
    assert.deepEqual(await search('  '), { items: [], hasMore: false });
    await agent.get(endpoint).query({ q: 'x', kind: 'CREDENTIAL' }).expect(400);
    await agent
      .get(endpoint)
      .query({ q: 'x'.repeat(161) })
      .expect(400);
    const projectId = randomUUID(),
      serviceId = randomUUID(),
      repo = randomUUID(),
      definition = randomUUID();
    const owned = { project_id: projectId, ...time };
    const serverId = randomUUID();
    const retiredServerId = randomUUID();
    await db
      .insertInto('projects')
      .values({ id: projectId, name: '样例项目', slug: 'fixture', created_by: root.id, ...time })
      .execute();
    await db
      .insertInto('servers')
      .values([
        {
          id: serverId,
          name: 'Fixture 节点_100%!',
          host: '192.0.2.44',
          username: 'deploy',
          is_active: 1,
          ...time,
        },
        {
          id: retiredServerId,
          name: 'Fixture 已删除节点',
          host: '192.0.2.45',
          username: 'deploy',
          is_active: 0,
          ...time,
        },
      ])
      .execute();
    await db
      .insertInto('server_groups')
      .values([
        { id: randomUUID(), name: 'Fixture 分组', created_at: time.created_at },
        ...Array.from({ length: 32 }, (_, i) => ({
          id: randomUUID(),
          name: '分页组' + i,
          created_at: time.created_at,
        })),
      ])
      .execute();
    await db
      .insertInto('services')
      .values([
        { id: serviceId, name: 'Fixture 服务', slug: 'web', ...owned },
        {
          id: randomUUID(),
          name: 'Fixture 内部服务',
          slug: graphUnscopedArtifactServiceSlug,
          ...owned,
        },
        {
          id: randomUUID(),
          name: 'Fixture 归档服务',
          slug: 'old-web',
          archived_at: time.created_at,
          ...owned,
        },
      ])
      .execute();
    await db
      .insertInto('service_addresses')
      .values({
        id: randomUUID(),
        service_id: serviceId,
        name: '访问入口',
        url: 'https://web.example.test/app',
        position: 0,
      })
      .execute();
    await db
      .insertInto('repositories')
      .values({
        id: repo,
        name: 'Fixture 仓库',
        clone_url: 'https://scm.example.test/app.git',
        ...owned,
      })
      .execute();
    await db
      .insertInto('project_environment_sets')
      .values({ id: randomUUID(), name: 'Fixture 测试变量', ...owned })
      .execute();
    await db
      .insertInto('project_artifact_definitions')
      .values({
        id: definition,
        name: 'Fixture 镜像',
        slug: 'sample/image',
        kind: 'DOCKER_IMAGE',
        description: '',
        ...owned,
      })
      .execute();
    const planId = randomUUID();
    await db
      .insertInto('operation_plans')
      .values({ id: planId, name: 'Fixture 巡检', created_by: root.id, ...time })
      .execute();
    await db
      .insertInto('operation_plan_versions')
      .values({
        id: randomUUID(),
        plan_id: planId,
        version: 1,
        definition_json: JSON.stringify({ projectId }),
        created_by: root.id,
        created_at: time.created_at,
      })
      .execute();
    const logical = randomUUID(),
      replica = randomUUID(),
      commit = 'a'.repeat(40),
      manifestSha = 'b'.repeat(40);
    const artifact = {
      project_id: projectId,
      service_id: serviceId,
      artifact_definition_id: definition,
      artifact_type: 'DOCKER_IMAGE',
      storage_type: 'REGISTRY_IMAGE',
      storage_key: 'sample/image:release-v1',
      created_at: time.created_at,
      image_repository: 'sample/image',
      image_tag: 'release-v1',
      image_digest: 'sha256:' + 'c'.repeat(64),
      source_commit: commit,
    };
    await db
      .insertInto('artifacts')
      .values([
        { ...artifact, id: logical, logical_artifact_id: logical },
        { ...artifact, id: replica, logical_artifact_id: logical },
        { ...artifact, id: randomUUID(), image_tag: 'pruned-tag', pruned_at: time.created_at },
        { ...artifact, id: randomUUID(), image_tag: 'temporary-tag', temporary_root_id: logical },
      ])
      .execute();
    await db
      .insertInto('artifact_sources')
      .values({
        artifact_id: replica,
        position: 0,
        repository_id: repo,
        commit_sha: manifestSha,
        git_ref: null,
        commit_subject: null,
        workspace_run_id: null,
        workspace_node_run_id: null,
        path: null,
      })
      .execute();
    const all = await search(' FiXtUrE ');
    assert.equal(all.items[0].id, projectId);
    assert.equal(all.hasMore, false);
    assert.deepEqual(
      all.items.map((i) => i.kind).sort(),
      [
        'PROJECT',
        'SERVICE',
        'SERVER',
        'SERVER_GROUP',
        'REPOSITORY',
        'ENVIRONMENT_SET',
        'ARTIFACT_DEFINITION',
        'OPERATION_PLAN',
      ].sort(),
    );
    const services = (await search('web.example', 'SERVICE')).items;
    assert.deepEqual(services, [
      {
        kind: 'SERVICE',
        id: serviceId,
        name: 'Fixture 服务',
        identifier: 'web',
        projectId,
        projectName: '样例项目',
      },
    ]);
    for (const term of ['_', '%', '!', '192.0.2.44:22'])
      assert.equal((await search(term, 'SERVER')).items.length, 1);
    assert.deepEqual((await search('192.0.2.45', 'SERVER')).items, []);
    assert.deepEqual(
      (await search('sample/image')).items.map((i) => i.id),
      [definition],
    );
    for (const term of [
      logical,
      replica,
      manifestSha.slice(0, 9),
      commit.slice(0, 9),
      'release-v1',
      'sample/image:release-v1',
      'sha256:cccc',
    ]) {
      assert.deepEqual(
        (await search(term, 'ARTIFACT_VERSION')).items.map((i) => i.id),
        [logical],
        term,
      );
    }
    for (const term of ['pruned-tag', 'temporary-tag'])
      assert.deepEqual((await search(term)).items, []);
    const imageId = 'sha256:' + '1234567890abcdef'.repeat(4);
    const imageDigest = 'sha256:' + 'abcdef0123456789'.repeat(4);
    const inventory = [
      {
        imageId,
        tags: ['veyops-build/internal:v1', 'team/app:stable', 'mirror/alias:rc_3'],
        digests: ['registry.local/team/app@' + imageDigest],
        size: '12MB',
        createdAt: '2026-01-01',
      },
    ];
    const danglingImage = 'sha256:' + 'f'.repeat(64);
    inventory.push({
      imageId: danglingImage,
      tags: [],
      digests: [],
      size: '1MB',
      createdAt: '2026-01-01',
    });
    for (const [id, host] of [
      [serverId, '192.0.2.44'],
      [retiredServerId, '192.0.2.45'],
    ]) {
      await db
        .insertInto('server_image_inventories')
        .values({
          server_id: id,
          endpoint: JSON.stringify([id, host, 22, 'deploy', '']),
          observed_at: time.created_at,
          images_json: JSON.stringify(inventory),
        })
        .execute();
    }
    for (const query of [
      imageId,
      imageId.slice(7, 19),
      'team/app',
      'RC_3',
      imageDigest,
      'registry.local/team/app@' + imageDigest,
    ]) {
      const { items } = await search(query, 'DOCKER_IMAGE');
      assert.equal(items.length, 1, query);
      assert.equal(items[0].serverId, serverId);
      assert.equal(items[0].imageId, imageId);
      assert.match(items[0].identifier, /Fixture 节点.*1234567890ab/);
    }
    assert.equal((await search('mirror/alias:rc_3')).items[0].name, 'mirror/alias:rc_3');
    const danglingHit = (await search(danglingImage, 'DOCKER_IMAGE')).items[0];
    assert.equal(danglingHit.name, '无标签镜像');
    assert.equal(danglingHit.imageId, danglingImage);
    await db
      .updateTable('servers')
      .set({ is_active: 1 })
      .where('id', '=', retiredServerId)
      .execute();
    const copies = (await search(imageId, 'DOCKER_IMAGE')).items;
    assert.deepEqual(copies.map((hit) => hit.serverId).sort(), [serverId, retiredServerId].sort());
    assert.equal(new Set(copies.map((hit) => hit.id)).size, 2);
    await db
      .updateTable('servers')
      .set({ is_active: 0 })
      .where('id', '=', retiredServerId)
      .execute();
    assert.deepEqual((await search('rc%3', 'DOCKER_IMAGE')).items, []);
    await db.updateTable('servers').set({ port: 2222 }).where('id', '=', serverId).execute();
    assert.deepEqual((await search('team/app', 'DOCKER_IMAGE')).items, []);
    const registryId = randomUUID();
    const repository = 'release/app';
    await db
      .insertInto('registries')
      .values({
        id: registryId,
        name: '演示仓库',
        registry_url: 'reg.test:5010',
        created_at: time.created_at,
      })
      .execute();
    await db
      .insertInto('registry_repositories')
      .values({ registry_id: registryId, repository })
      .execute();
    await db
      .insertInto('registry_tags')
      .values([
        { registry_id: registryId, repository, tag: 'v1', page_after: null },
        { registry_id: registryId, repository, tag: 'Release_RC', page_after: 'v1' },
      ])
      .execute();
    const repoHit = (await search('reg.test:5010/release/app')).items;
    assert.deepEqual(repoHit, [
      {
        kind: 'DOCKER_IMAGE',
        id: registryId + '/' + repository,
        registryId,
        repository,
        name: repository,
        identifier: '演示仓库',
      },
    ]);
    for (const query of [
      'Release_RC',
      'release/app:Release_RC',
      'reg.test:5010/release/app:Release_RC',
    ]) {
      const items = (await search(query, 'DOCKER_IMAGE')).items;
      assert.deepEqual(items, [
        { ...repoHit[0], name: 'release/app:Release_RC', tag: 'Release_RC', after: 'v1' },
      ]);
    }
    assert.deepEqual((await search(imageDigest, 'DOCKER_IMAGE')).items, []);
    const truncated = await search('分页组');
    assert.equal(truncated.items.length, 30);
    assert.equal(truncated.hasMore, true);
    await db
      .updateTable('projects')
      .set({ deleted_at: Date.now() })
      .where('id', '=', projectId)
      .execute();
    assert.deepEqual((await search('fixture')).items.map((i) => i.kind).sort(), [
      'SERVER',
      'SERVER_GROUP',
    ]);
    assert.deepEqual((await search(manifestSha)).items, []);
  } finally {
    await app.close();
    await rm(dir, { recursive: true, force: true });
  }
}

test('SQLite global resource search scopes, ranking and logical versions', () => checkSearch());
test(
  'PostgreSQL global resource search scopes, ranking and logical versions',
  { skip: !process.env.VEYOPS_TEST_POSTGRES_URL },
  async () => {
    const { postgresTestUrl, withIsolatedPostgres } =
      await import('./helpers/isolated-postgres.js');
    await withIsolatedPostgres(postgresTestUrl!, checkSearch);
  },
);
