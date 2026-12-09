import 'reflect-metadata';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../core/database/database.service';
import { ImageInventoryService, inventoryImages } from '../modules/images/image-inventory.service';
import { registryImagePage } from '../modules/registries/registry-connection';
import type { ServersService } from '../modules/servers/servers.service';
import type { SshService } from '../infrastructure/ssh/ssh.service';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

const imageId = 'sha256:' + 'a'.repeat(64),
  otherId = 'sha256:' + 'b'.repeat(64),
  digest = 'sha256:' + 'c'.repeat(64);
function row(ID = imageId, Tag = 'v1', Digest = digest) {
  return {
    Id: ID,
    RepoTags: Tag === '<none>' ? null : ['test/site:' + Tag],
    RepoDigests: Digest === '<none>' ? null : ['test/site@' + Digest],
    Created: 1780000000,
    Size: 2000000,
  };
}
test('Engine inventory retains tags and digests under immutable IDs', () => {
  assert.deepEqual(inventoryImages([row()])[0]?.tags, ['test/site:v1']);
  assert.deepEqual(inventoryImages([row(imageId, '<none>', '<none>')])[0]?.digests, []);
  assert.throws(() => inventoryImages([row('invalid')]));
});

async function checkInventory(pg?: string) {
  process.env.DATABASE_CLIENT = pg ? 'postgres' : 'sqlite';
  if (pg) process.env.DATABASE_URL = pg;
  else process.env.DATABASE_PATH = ':memory:';
  const database = new DatabaseService();
  await database.onModuleInit();
  try {
    const db = database.db;
    const time = { created_at: Date.now(), updated_at: Date.now() };
    const projectId = randomUUID(),
      serverId = randomUUID(),
      artifactId = randomUUID(),
      serviceId = randomUUID();
    await db
      .insertInto('servers')
      .values({ id: serverId, name: '构建主机', host: '192.0.2.1', username: 'test', ...time })
      .execute();
    const ownerId = randomUUID();
    await db
      .insertInto('users')
      .values({ id: ownerId, username: 'fixture-owner', password_hash: 'unused', ...time })
      .execute();
    await db
      .insertInto('projects')
      .values({
        id: projectId,
        name: '镜像关联',
        slug: 'image-links',
        created_by: ownerId,
        ...time,
      })
      .execute();
    await db
      .insertInto('services')
      .values({ id: serviceId, name: '示例', slug: 'web', project_id: projectId, ...time })
      .execute();
    await db
      .insertInto('artifacts')
      .values({
        id: artifactId,
        project_id: projectId,
        service_id: serviceId,
        server_id: serverId,
        artifact_type: 'DOCKER_IMAGE',
        storage_type: 'REMOTE_IMAGE',
        storage_key: 'test/site:v1',
        created_at: Date.now(),
        image_repository: 'test/site',
        image_tag: 'v1',
        image_digest: imageId,
      })
      .execute();
    let output = [row()],
      online = true,
      host = '192.0.2.1',
      calls = 0;
    const inventory = new ImageInventoryService(
      database,
      {
        get: async (id: string) => ({
          id,
          host,
          port: 22,
          username: 'test',
          hostKeyFingerprint: 'pinned',
        }),
      } as unknown as ServersService,
      {
        withDocker: async (
          _server: unknown,
          _opts: unknown,
          run: (engine: unknown) => Promise<unknown>,
        ) => {
          calls++;
          if (!online) throw Error('offline');
          return run({
            json: async () =>
              output.length
                ? [{ ...output[0], RepoTags: output.flatMap((r) => r.RepoTags ?? []) }]
                : [],
          });
        },
      } as unknown as SshService,
    );
    const live = await inventory.refresh(serverId);
    assert.equal(live.items[0]?.artifacts[0]?.artifactId, artifactId);
    assert.equal(live.items[0]?.artifacts[0]?.match, 'IDENTITY');
    await assert.rejects(inventory.assertRemovable(serverId, imageId), /产物详情/);
    assert.match(
      (await inventory.importTagConflicts(serverId, [{ imageId, tags: ['test/site:v1'] }]))[0]!,
      /产物/,
    );
    output = [row(otherId, 'unrelated', '<none>')];
    assert.match(
      (
        await inventory.importTagConflicts(serverId, [{ imageId, tags: ['test/site:unrelated'] }])
      )[0]!,
      /其他镜像/,
    );
    assert.deepEqual(
      await inventory.importTagConflicts(serverId, [
        { imageId: otherId, tags: ['test/site:unrelated'] },
      ]),
      [],
    );
    output = [row(otherId, 'v1', '<none>')];
    await inventory.afterRegistration(serverId);
    const drift = await inventory.refresh(serverId);
    assert.equal(drift.items[0]?.artifacts[0]?.match, 'TAG_CHANGED');
    await assert.rejects(inventory.assertTagWritable(serverId, 'docker.io/test/site:v1'), /产物/);
    online = false;
    const cached = await inventory.refresh(serverId);
    assert.ok(cached.stale);
    assert.ok(cached.observedAt! >= drift.observedAt!);
    assert.deepEqual(cached.items, drift.items);
    await assert.rejects(inventory.assertRemovable(serverId, otherId), /镜像清单/);
    host = '192.0.2.2';
    assert.equal((await inventory.refresh(serverId)).observedAt, null);
    online = true;
    output = [];
    assert.deepEqual((await inventory.refresh(serverId)).items, []);
    await assert.rejects(inventory.assertTagWritable(serverId, 'test/site:v1'), /已登记/);
    assert.ok(calls >= 8);

    const definitionId = randomUUID(),
      secondVersion = randomUUID(),
      replica = randomUUID(),
      removedProject = randomUUID();
    await db
      .insertInto('servers')
      .values({ id: replica, name: '副本', host: '192.0.2.3', username: 'test', ...time })
      .execute();
    await db
      .insertInto('projects')
      .values({
        id: removedProject,
        name: '已删除',
        slug: 'removed',
        created_by: ownerId,
        deleted_at: Date.now(),
        ...time,
      })
      .execute();
    const oldService = randomUUID();
    await db
      .insertInto('services')
      .values({ id: oldService, name: '旧服务', slug: 'old', project_id: removedProject, ...time })
      .execute();
    await db
      .insertInto('project_artifact_definitions')
      .values({
        id: definitionId,
        project_id: projectId,
        slug: 'test/site',
        name: '站点镜像',
        kind: 'DOCKER_IMAGE',
        description: '',
        ...time,
      })
      .execute();
    await db
      .updateTable('artifacts')
      .set({ artifact_definition_id: definitionId })
      .where('id', '=', artifactId)
      .execute();
    const version = (id: string, tag: string) => ({
      id,
      project_id: projectId,
      service_id: serviceId,
      server_id: serverId,
      artifact_type: 'DOCKER_IMAGE',
      storage_type: 'REMOTE_IMAGE',
      storage_key: 'test/site:' + tag,
      image_repository: 'test/site',
      image_tag: tag,
      image_digest: imageId,
      created_at: Date.now(),
    });
    await db
      .insertInto('artifacts')
      .values([
        { ...version(secondVersion, 'v2'), artifact_definition_id: definitionId },
        { ...version(randomUUID(), 'retired'), project_id: removedProject, service_id: oldService },
        { ...version(randomUUID(), 'temporary'), temporary_root_id: randomUUID() },
        {
          ...version(randomUUID(), 'unused'),
          storage_type: 'REGISTRY_IMAGE',
          storage_key: 'other/site@' + digest,
          image_digest: digest,
          archive_image_id: imageId,
        },
      ])
      .execute();
    output = ['v1', 'v2', 'retired', 'temporary'].map((tag) => row(imageId, tag));
    const linked = (await inventory.refresh(serverId)).items[0]!.artifacts;
    assert.deepEqual(
      new Set(linked.map((v) => v.artifactId)),
      new Set([artifactId, secondVersion]),
    );
    assert.ok(
      linked.every(
        (v) =>
          v.definitionId === definitionId &&
          v.projectName === '镜像关联' &&
          v.relation === 'REGISTERED',
      ),
    );
    assert.deepEqual(
      new Set(linked.map((v) => v.reference)),
      new Set(['test/site:v1', 'test/site:v2']),
    );
    const copies = (await inventory.refresh(replica)).items[0]!.artifacts;
    assert.deepEqual(
      new Set(copies.map((v) => v.artifactId)),
      new Set([artifactId, secondVersion]),
    );
    assert.ok(copies.every((v) => v.relation === 'MATCHING_REFERENCE'));
    await assert.rejects(inventory.assertRemovable(replica, imageId), /产物详情/);
    // Unrelated aliases, or the same manifest digest under another repository, cannot prove a replica.
    output = [row(imageId, 'unrelated')];
    assert.deepEqual((await inventory.refresh(replica)).items[0]!.artifacts, []);
    await inventory.assertRemovable(replica, imageId);
    // The local registration is still protected, even when its original tag disappeared.
    assert.deepEqual((await inventory.refresh(serverId)).items[0]!.artifacts, []);
    await assert.rejects(inventory.assertRemovable(serverId, imageId), /实物记录保护/);
    await assert.rejects(inventory.assertTagWritable(serverId, 'test/site:v2'), /已登记/);
    output = [row(otherId, 'retired')];
    assert.deepEqual((await inventory.refresh(serverId)).items[0]!.artifacts, []);
    await assert.rejects(inventory.assertRemovable(serverId, otherId), /实物记录保护/);
  } finally {
    await database.onApplicationShutdown();
  }
}
test('SQLite inventory protects linked or retagged artifacts and preserves the last successful observation', () =>
  checkInventory());
test(
  'PostgreSQL inventory protects linked artifacts and handles unreachable and empty hosts',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, checkInventory),
);

test('Registry catalog and tag listing paginate without sending registry credentials to another origin', async (t) => {
  let mode = 'catalog';
  const requests: string[] = [];
  t.mock.method(globalThis, 'fetch', async (url: URL, options: RequestInit) => {
    requests.push(url.href);
    assert.equal(options.redirect, 'manual');
    if (mode === 'challenge')
      return new Response(null, {
        status: 401,
        headers: { 'www-authenticate': 'Bearer realm="https://somewhere.invalid/token"' },
      });
    if (mode === 'tags') return Response.json({ tags: ['v1'] });
    return Response.json(
      { repositories: ['team/app'] },
      { headers: { link: '</v2/_catalog?n=100&last=team%2Fapp>; rel="next"' } },
    );
  });
  assert.deepEqual(await registryImagePage('registry.example', undefined), {
    entries: ['team/app'],
    next: 'team/app',
  });
  mode = 'tags';
  assert.deepEqual(
    (await registryImagePage('registry.example', undefined, 'team/app', 'v0')).entries,
    ['v1'],
  );
  assert.match(requests[1]!, /tags\/list\?n=100&last=v0$/);
  await assert.rejects(registryImagePage('registry.example', undefined, '../token'), /路径/);
  mode = 'challenge';
  await assert.rejects(
    registryImagePage('registry.example', { username: 'test', password: 'fixture' }),
    /不受信任/,
  );
  assert.equal(requests.length, 3);
});
