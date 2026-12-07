import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { access, mkdtemp, readFile, readdir, rm, stat, utimes, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import { after, test } from 'node:test';
import { gzipSync } from 'node:zlib';
import { dockerSaveFixture, sha256, tarFixture } from './helpers/docker-save-fixture';

const workspace = mkdtemp(join(tmpdir(), 'veyops-offline-images-'));
after(async () => rm(await workspace, { recursive: true, force: true }));
async function modules() {
  process.env.DATA_DIR = await workspace;
  return import('../modules/images/offline-image-archive.js');
}
async function inspect(archive: Buffer) {
  await modules();
  const { inspectDockerSave } = await import('../modules/images/docker-save-archive.js');
  const path = join(await workspace, randomUUID());
  await writeFile(path, archive);
  try {
    return await inspectDockerSave(path);
  } finally {
    await rm(path);
  }
}

test('docker save previews multiple image IDs, names, platforms and shared layers', async () => {
  const first = dockerSaveFixture(['example/web:v1', 'example/web:stable']);
  const second = dockerSaveFixture([], 'arm64');
  const entries: [string, Buffer][] = [
    ['manifest.json', Buffer.from(JSON.stringify([...first.manifest, ...second.manifest]))],
    ...first.entries.slice(1),
    second.entries[1]!,
  ];
  const images = await inspect(tarFixture(entries));
  assert.deepEqual(
    images.map(({ imageId, tags, platform }) => [imageId, tags, platform]),
    [
      [first.imageId, ['example/web:v1', 'example/web:stable'], 'linux/amd64'],
      [second.imageId, [], 'linux/arm64'],
    ],
  );
});

test('many layers share the archive file without accumulating close listeners', async () => {
  const layers: [string, Buffer][] = Array.from({ length: 20 }, (_, i) => {
    const data = tarFixture([['entry', Buffer.from(String(i))]]);
    return [sha256(data) + '/layer.tar', data];
  });
  const config = Buffer.from(
    JSON.stringify({
      os: 'linux',
      architecture: 'amd64',
      rootfs: { type: 'layers', diff_ids: layers.map(([, data]) => 'sha256:' + sha256(data)) },
    }),
  );
  const name = sha256(config) + '.json';
  const manifest = [{ Config: name, Layers: layers.map(([path]) => path), RepoTags: [] }];
  const warnings: string[] = [];
  const onWarning = (warning: Error) => {
    if (warning.name === 'MaxListenersExceededWarning') warnings.push(warning.message);
  };
  process.on('warning', onWarning);
  try {
    const images = await inspect(
      tarFixture([
        ['manifest.json', Buffer.from(JSON.stringify(manifest))],
        [name, config],
        ...layers,
      ]),
    );
    assert.equal(images[0]?.imageId, 'sha256:' + sha256(config));
    await new Promise<void>((resolve) => setImmediate(resolve));
    assert.deepEqual(warnings, []);
  } finally {
    process.off('warning', onWarning);
  }
});

function modernFixture() {
  const tags = ['example/api:v2'];
  const { entries, imageId } = dockerSaveFixture(tags);
  const layer = gzipSync(entries[2]![1]);
  const layerHash = sha256(layer);
  const config = entries[1]![1];
  const configPath = 'blobs/sha256/' + imageId.slice(7);
  const layerPath = 'blobs/sha256/' + layerHash;
  const manifest = Buffer.from(
    JSON.stringify({
      schemaVersion: 2,
      config: { digest: imageId, size: config.length },
      layers: [{ digest: 'sha256:' + layerHash, size: layer.length }],
    }),
  );
  const desc = {
    mediaType: 'application/vnd.oci.image.manifest.v1+json',
    digest: 'sha256:' + sha256(manifest),
    size: manifest.length,
    annotations: {
      'io.containerd.image.name': 'docker.io/example/api:v2',
      'org.opencontainers.image.ref.name': 'v2',
    },
  };
  const parts: [string, Buffer][] = [
    [
      'manifest.json',
      Buffer.from(JSON.stringify([{ Config: configPath, Layers: [layerPath], RepoTags: tags }])),
    ],
    [configPath, config],
    [layerPath, layer],
    ['blobs/sha256/' + sha256(manifest), manifest],
    ['oci-layout', Buffer.from('{"imageLayoutVersion":"1.0.0"}')],
    ['index.json', Buffer.from(JSON.stringify({ schemaVersion: 2, manifests: [desc] }))],
  ];
  return { parts, desc, imageId };
}

test('Docker and OCI metadata agree on tag ownership and compressed layers', async () => {
  const { parts, desc, imageId } = modernFixture();
  const [image] = await inspect(tarFixture(parts));
  assert.equal(image?.imageId, imageId);
  assert.deepEqual(image.tags, ['example/api:v2']);
  desc.annotations['io.containerd.image.name'] = 'other/app:v2';
  parts[5]![1] = Buffer.from(JSON.stringify({ schemaVersion: 2, manifests: [desc] }));
  await assert.rejects(() => inspect(tarFixture(parts)), /标签与 Docker/);
});

const ociIndex = 'application/vnd.oci.image.index.v1+json';
const dockerList = 'application/vnd.docker.distribution.manifest.list.v2+json';
function nestedFixture(
  children: (leaf: Record<string, unknown>) => Record<string, unknown>[],
  levels = 2,
) {
  const { parts, desc, imageId } = modernFixture();
  const { annotations, ...manifest } = desc;
  let manifests = children({ ...manifest, platform: { os: 'linux', architecture: 'amd64' } });
  for (let depth = 0; depth < levels; depth++) {
    const mediaType = depth % 2 ? dockerList : ociIndex;
    const document = Buffer.from(JSON.stringify({ schemaVersion: 2, mediaType, manifests }));
    const hash = sha256(document);
    parts.push(['blobs/sha256/' + hash, document]);
    manifests = [{ mediaType, digest: 'sha256:' + hash, size: document.length }];
  }
  manifests[0]!.annotations = annotations;
  parts[5]![1] = Buffer.from(JSON.stringify({ schemaVersion: 2, manifests }));
  return { parts, imageId };
}

test('nested single-platform OCI indexes and Docker manifest lists bind the outer tag to its validated image', async () => {
  const { parts, imageId } = nestedFixture((leaf) => [leaf]);
  const [image] = await inspect(tarFixture(parts));
  assert.deepEqual(
    [image?.imageId, image?.platform, image?.tags],
    [imageId, 'linux/amd64', ['example/api:v2']],
  );
});

test('rejects ambiguous, incomplete, inconsistent and excessively deep nested indexes', async () => {
  const cases: [ReturnType<typeof nestedFixture>, RegExp][] = [
    [nestedFixture((leaf) => [leaf, leaf]), /单一目标平台/],
    [nestedFixture((leaf) => [{ ...leaf, size: 1 }]), /大小校验/],
    [
      nestedFixture((leaf) => [{ ...leaf, digest: 'sha256:' + '0'.repeat(64) }]),
      /缺少.*单一目标平台/,
    ],
    [
      nestedFixture((leaf) => [{ ...leaf, platform: { os: 'linux', architecture: 'arm64' } }]),
      /平台与镜像配置/,
    ],
    [
      nestedFixture((leaf) => [
        { ...leaf, annotations: { 'io.containerd.image.name': 'other/app:v1' } },
      ]),
      /标签与 Docker/,
    ],
    [nestedFixture((leaf) => [leaf], 9), /层级/],
  ];
  for (const [{ parts }, pattern] of cases)
    await assert.rejects(() => inspect(tarFixture(parts)), pattern);
  const { parts } = nestedFixture((leaf) => [leaf]);
  const nested = parts.at(-1)![1];
  nested[0] ^= 1;
  await assert.rejects(() => inspect(tarFixture(parts)), /摘要校验/);
});

test('broken, conflicting and unsupported archives fail before target access', async () => {
  const { archive, entries, manifest } = dockerSaveFixture();
  const reManifest = (value: string) =>
    tarFixture([['manifest.json', Buffer.from(value)], ...entries.slice(1)]);
  const cases: [Buffer, RegExp][] = [
    [archive.subarray(0, -512), /结束标记/],
    [tarFixture([...entries, ['../another', Buffer.from('x')]]), /路径/],
    [tarFixture([...entries, ['link', Buffer.alloc(0), '2']]), /普通文件/],
    [tarFixture([...entries, entries[0]!]), /重复路径/],
    [tarFixture([['etc/os-release', Buffer.from('ID=x')]]), /docker image save/],
    [tarFixture([entries[0]!, [entries[1]![0], Buffer.from('{}')], entries[2]!]), /Image ID/],
    [tarFixture([entries[0]!, entries[1]!, [entries[2]![0], Buffer.from('tampered')]]), /SHA-256/],
    [tarFixture([entries[0]!, entries[1]!]), /缺少/],
    [
      tarFixture([
        ...entries,
        [
          'repositories',
          Buffer.from(JSON.stringify({ 'another/app': { stable: '0'.repeat(64) } })),
        ],
      ]),
      /标签与 Docker/,
    ],
    [
      reManifest(JSON.stringify(manifest).replace('"RepoTags"', '"RepoTags":[], "RepoTags"')),
      /重复字段/,
    ],
    [reManifest(JSON.stringify(manifest).replace('"RepoTags"', '"repotags"')), /歧义字段/],
  ];
  for (const [data, pattern] of cases) await assert.rejects(() => inspect(data), pattern);
  const corrupt = Buffer.from(archive);
  corrupt[0] ^= 1;
  await assert.rejects(() => inspect(corrupt), /文件头校验/);
});

test('uploaded gzip previews bind user, target and immutable bytes; task survives preview expiration', async () => {
  const {
    stageImageImport,
    getStagedImageImport,
    retainImageImport,
    imageImportTaskPath,
    removeImageImport,
    cleanupImageImportPreviews,
  } = await modules();
  const { archive, imageId } = dockerSaveFixture([]);
  const gzip = gzipSync(archive);
  const ctx = { userId: randomUUID(), serverId: randomUUID(), targetHash: 'target-fingerprint' };
  const preview = await stageImageImport(
    Readable.from([gzip.subarray(0, 1), gzip.subarray(1)]),
    ctx,
  );
  const { uploadId } = preview;
  assert.deepEqual(preview.images[0]?.tags, []);
  assert.equal(preview.images[0]?.imageId, imageId);
  assert.equal(preview.checksum, sha256(gzip));
  assert.equal(preview.sizeBytes, gzip.length);
  assert.equal(
    (await getStagedImageImport(uploadId, ctx.userId, ctx.serverId)).targetHash,
    ctx.targetHash,
  );
  await assert.rejects(() => getStagedImageImport(uploadId, randomUUID(), ctx.serverId), /不存在/);
  await assert.rejects(() => getStagedImageImport(uploadId, ctx.userId, randomUUID()), /不存在/);
  const taskId = randomUUID();
  const key = 'logs/2026/12/' + taskId + '.log';
  await retainImageImport(uploadId, ctx.userId, ctx.serverId, taskId, key);
  const durable = await imageImportTaskPath(taskId, key);
  const staging = join(await workspace, 'image-import-previews', uploadId);
  const meta = join(staging, 'preview.json');
  const expired = JSON.parse(await readFile(meta, 'utf8'));
  expired.preview.expiresAt = Date.now() - 1000;
  await writeFile(meta, JSON.stringify(expired));
  await assert.rejects(() => getStagedImageImport(uploadId, ctx.userId, ctx.serverId), /过期/);
  const past = new Date(Date.now() - 3600000);
  await utimes(meta, past, past);
  await cleanupImageImportPreviews();
  await assert.rejects(() => access(staging));
  assert.equal((await stat(durable)).nlink, 1);
  assert.deepEqual(await readFile(durable), gzip);
  await removeImageImport(taskId, key);
  await assert.rejects(() => imageImportTaskPath(taskId, key), /不存在/);
  await assert.rejects(() => stageImageImport(Readable.from([gzip.subarray(0, -5)]), ctx), /gzip/);
  assert.deepEqual(await readdir(join(await workspace, 'image-import-previews')), []);
});
