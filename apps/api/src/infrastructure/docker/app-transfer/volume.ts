import { createHash, randomUUID } from 'node:crypto';
import { createReadStream, createWriteStream } from 'node:fs';
import { posix } from 'node:path';
import { Transform, type Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { extract } from 'tar-stream';
import { DockerEngine, readBytes } from '../engine';
import { DockerResources } from '../resources';
import { containerPath } from '../containers';
import {
  check,
  hash,
  imageId,
  maxFile,
  objectName,
  transferOwner,
  type TreeReceipt,
} from './types';

export function meter(limit: number, observe?: (b: Buffer) => void) {
  let size = 0;
  return new Transform({
    transform(b: Buffer, _e, cb) {
      size += b.length;
      if (size > limit) return cb(Error('归档超过大小上限'));
      observe?.(b);
      cb(null, b);
    },
  });
}
export async function saveStream(
  stream: Readable,
  file: string,
  limit: number,
  signal: AbortSignal,
) {
  const sha = createHash('sha256');
  let bytes = 0;
  await pipeline(
    stream,
    meter(limit, (b) => {
      sha.update(b);
      bytes += b.length;
    }),
    createWriteStream(file, { flags: 'wx', mode: 0o600 }),
    { signal },
  );
  return { bytes, sha256: sha.digest('hex') };
}
// Inspect the archive without extracting paths on the manager. Reject link/device semantics we cannot verify.
export async function treeReceipt(input: Readable, signal: AbortSignal): Promise<TreeReceipt> {
  const tar = extract(),
    entries = new Map<string, unknown[]>();
  let files = 0,
    directories = 0,
    bytes = 0;
  tar.on('entry', (h, stream, next) => {
    void (async () => {
      const header = h as typeof h & { mode?: number; uid?: number; gid?: number };
      let name = h.name.replace(/\/+$/, '');
      while (name.startsWith('./')) name = name.slice(2);
      if (!name) name = '.';
      check(
        !Object.keys((h as typeof h & { pax?: Record<string, string> }).pax ?? {}).some((k) =>
          /xattr|acl/i.test(k),
        ),
        '包含扩展属性或 ACL 的卷需要专用备份',
      );
      check(
        !posix.isAbsolute(h.name) &&
          !name.includes('\\') &&
          !/[\x00-\x1f]/.test(name) &&
          !name.split('/').includes('..') &&
          name.length < 1024 &&
          posix.normalize(name) === name,
        '卷归档路径无效',
      );
      check(
        h.type === 'file' || h.type === 'directory',
        '卷包含链接、设备或其他特殊文件，需要专用备份',
      );
      check(
        (name !== '.' || h.type === 'directory') && !entries.has(name) && entries.size < 100000,
        '卷归档路径重复或数量超限',
      );
      const { mode = 0, uid = 0, gid = 0 } = header;
      check(
        Number.isSafeInteger(uid) &&
          uid >= 0 &&
          Number.isSafeInteger(gid) &&
          gid >= 0 &&
          (mode & 0o7000) === 0,
        '不支持的卷文件权限或所有者',
      );
      const content = createHash('sha256');
      let n = 0;
      for await (const b of stream) {
        n += b.length;
        content.update(b);
      }
      check(n === h.size && (h.type !== 'directory' || !n), '卷归档条目损坏');
      if (h.type === 'file') {
        files++;
        bytes += n;
      } else if (name !== '.') directories++;
      entries.set(name, [h.type, mode & 0o777, uid, gid, n, content.digest('hex')]);
    })().then(next, (e) => tar.destroy(e));
  });
  await pipeline(input, meter(maxFile), tar, { signal });
  for (const name of entries.keys()) {
    let parent = posix.dirname(name);
    while (parent !== '.') {
      check(entries.get(parent)?.[0] !== 'file', '卷归档目录结构无效');
      parent = posix.dirname(parent);
    }
  }
  return {
    files,
    directories,
    bytes,
    digest: hash([...entries].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))),
  };
}
export async function volumeAccess<T>(
  e: DockerEngine,
  volume: string,
  image: string,
  write: boolean,
  owner: string,
  fn: (id: string, path: string) => Promise<T>,
) {
  check(objectName.test(volume) && imageId.test(image), '临时容器的镜像或卷身份无效');
  const api = new DockerResources(e),
    name = 'veyops-xfer-' + randomUUID(),
    path = '/veyops-' + randomUUID();
  // Never start this helper or execute code from the application image.
  const id = await api.create(name, {
    Image: image,
    User: '0:0',
    Entrypoint: ['/bin/false'],
    Healthcheck: { Test: ['NONE'] },
    Labels: { [transferOwner]: owner },
    HostConfig: {
      NetworkMode: 'none',
      ReadonlyRootfs: true,
      CapDrop: ['ALL'],
      SecurityOpt: ['no-new-privileges'],
      Mounts: [
        {
          Type: 'volume',
          Source: volume,
          Target: path,
          ReadOnly: !write,
          VolumeOptions: { NoCopy: true },
        },
      ],
    },
  });
  try {
    return await fn(id, path);
  } finally {
    await readBytes(await e.stream(containerPath(id) + '?force=0&v=1', 'DELETE'));
  }
}
export function getVolume(e: DockerEngine, id: string, path: string) {
  return e.stream(containerPath(id) + '/archive?' + new URLSearchParams({ path: path + '/.' }));
}
export async function putVolume(e: DockerEngine, id: string, path: string, file: string) {
  await readBytes(
    await e.stream(
      containerPath(id) + '/archive?' + new URLSearchParams({ path, noOverwriteDirNonDir: '1' }),
      'PUT',
      createReadStream(file),
      { 'Content-Type': 'application/x-tar' },
    ),
  );
}
