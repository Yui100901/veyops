import * as tar from 'tar-stream';
import { PassThrough, Readable } from 'node:stream';
import { finished, pipeline } from 'node:stream/promises';
import { createGunzip } from 'node:zlib';
import { type DockerEngine, readBytes } from './engine';
import { inspectImage, loadImage, tagImage } from './images';

// Publish a single untagged Docker-save manifest. Omitting the optional OCI index and
// legacy repositories map prevents either image store from implicitly assigning source tags.
export async function loadWithoutTags(engine: DockerEngine, compressed: Readable) {
  const extractor = tar.extract();
  const pack = tar.pack();
  const upload = new PassThrough();
  let manifestSeen = false;
  let entries = 0;
  let expanded = 0;
  extractor.on('entry', (header, entry, next) => {
    const copy = async () => {
      const name = header.name.replace(/^\.\//, '');
      if (++entries > 65536 || (expanded += header.size) > 8 * 1024 ** 3)
        throw Error('镜像归档展开后超过限制');
      if (name === 'manifest.json') {
        if (manifestSeen || header.type !== 'file') throw Error('镜像归档清单无效');
        const rows = JSON.parse((await readBytes(entry, 4 * 1024 ** 2)).toString('utf8'));
        if (
          !Array.isArray(rows) ||
          rows.length !== 1 ||
          typeof rows[0]?.Config !== 'string' ||
          !Array.isArray(rows[0].Layers)
        )
          throw Error('离线恢复仅支持单个平台的 Docker-save 归档');
        const bytes = Buffer.from(JSON.stringify([{ ...rows[0], RepoTags: [] }]));
        pack.entry({ name, size: bytes.length, type: 'file' }, bytes);
        manifestSeen = true;
      } else if (
        header.type === 'file' &&
        (/^blobs\/sha256\/[0-9a-f]{64}$/.test(name) ||
          /^(?:[0-9a-f]{64}\.json|[0-9a-f]{64}\/(?:VERSION|json|layer\.tar))$/.test(name))
      ) {
        await pipeline(entry, pack.entry({ name, size: header.size, type: 'file' }));
      } else {
        await finished(entry.resume());
      }
    };
    void copy().then(next, (err: Error) => extractor.destroy(err));
  });
  const transfer = pipeline(compressed, createGunzip(), extractor, { signal: engine.signal }).then(
    () => {
      if (!manifestSeen) throw Error('找不到镜像归档清单');
      pack.finalize();
    },
  );
  const tasks = [
    transfer,
    pipeline(pack, upload, { signal: engine.signal }),
    loadImage(engine, upload),
  ];
  try {
    await Promise.all(tasks);
  } catch (error) {
    compressed.destroy();
    extractor.destroy();
    pack.destroy();
    upload.destroy();
    await Promise.allSettled(tasks);
    throw error;
  }
}

export async function restorePinnedImage(
  engine: DockerEngine,
  archive: Readable,
  reference: string,
  id: string,
  platform?: string,
) {
  const prior = await inspectImage(engine, reference);
  if (prior && prior.Id !== id) throw Error('镜像归档目标标签已指向其他镜像');
  await loadWithoutTags(engine, archive);
  const actual = await inspectImage(engine, id);
  if (actual?.Id !== id || (platform && actual.Os + '/' + actual.Architecture !== platform))
    throw Error('目标 Docker 无法确认原始镜像 ID 或平台，已停止发布');
  const current = await inspectImage(engine, reference);
  if (current && current.Id !== id) throw Error('恢复期间目标标签已指向其他镜像');
  if (!current) await tagImage(engine, id, reference);
  if ((await inspectImage(engine, reference))?.Id !== id) throw Error('恢复后的镜像标签核验失败');
}
