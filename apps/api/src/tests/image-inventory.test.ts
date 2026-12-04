import 'reflect-metadata';
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../core/database/database.service';
import { ImageInventoryService, parseImageList } from '../modules/images/image-inventory.service';
import { registryImagePage } from '../modules/registries/registry-connection';
import type { ServersService } from '../modules/servers/servers.service';
import type { SshService } from '../infrastructure/ssh/ssh.service';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

const imageId = 'sha256:' + 'a'.repeat(64),
  otherId = 'sha256:' + 'b'.repeat(64),
  digest = 'sha256:' + 'c'.repeat(64);
function row(ID = imageId, Tag = 'v1', Digest = digest) {
  return JSON.stringify({
    ID,
    Repository: 'test/site',
    Tag,
    Digest,
    CreatedAt: '2026-12-03 00:00:00 +0000 UTC',
    Size: '2MB',
  });
}
test('Docker listing groups all tags and manifest digests under the immutable local image ID', () => {
  const [image] = parseImageList(
    [row(), row(imageId, 'v2'), row(imageId, '<none>', '<none>')].join('\n'),
  );
  assert.deepEqual(image?.tags, ['test/site:v1', 'test/site:v2']);
  assert.deepEqual(image?.digests, ['test/site@' + digest]);
  assert.deepEqual(parseImageList(''), []);
  assert.throws(() => parseImageList(row() + '\n{'));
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
    let output = row(),
      online = true,
      host = '192.0.2.1',
      calls = 0;
    const inventory = new ImageInventoryService(
      database,
      {
        get: async () => ({
          id: serverId,
          host,
          port: 22,
          username: 'test',
          hostKeyFingerprint: 'pinned',
        }),
      } as unknown as ServersService,
      {
        execute: async () => {
          calls++;
          return { exitCode: online ? 0 : 1, stdout: output };
        },
      } as unknown as SshService,
    );
    const live = await inventory.refresh(serverId);
    assert.equal(live.items[0]?.artifacts[0]?.artifactId, artifactId);
    assert.equal(live.items[0]?.artifacts[0]?.match, 'IDENTITY');
    await assert.rejects(inventory.assertRemovable(serverId, imageId), /产物详情/);
    output = row(otherId, 'v1', '<none>');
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
    output = '';
    assert.deepEqual((await inventory.refresh(serverId)).items, []);
    await assert.rejects(inventory.assertTagWritable(serverId, 'test/site:v1'), /已登记/);
    assert.ok(calls >= 8);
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
