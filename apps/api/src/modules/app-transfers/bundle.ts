import {
  createCipheriv,
  createDecipheriv,
  randomBytes,
  sign,
  verify,
  createPublicKey,
} from 'node:crypto';
import { createReadStream, createWriteStream } from 'node:fs';
import { open, readFile, stat, writeFile, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { createGunzip } from 'node:zlib';
import { extract, pack } from 'tar-stream';
import { inspectDockerSave } from '../images/docker-save-archive';
import {
  check,
  TransferError,
  hash,
  imageId,
  maxFile,
  maxPackage,
  objectName,
  safePath,
  type Manifest,
  type FileReceipt,
} from '../../infrastructure/docker/app-transfer/types';
import { meter, saveStream, treeReceipt } from '../../infrastructure/docker/app-transfer/volume';
import {
  portableConfig,
  portKey,
  safeLabels,
} from '../../infrastructure/docker/app-transfer/source';
import { isIP } from 'node:net';

const magic = Buffer.from('VEYAPP01'),
  headerLength = 80;
const allowed = /^(manifest\.json|compose\.yaml|(?:image|volume)-[0-9]{1,2}\.(?:tgz|tar))$/;
export const bundleName = (i: number, volume: boolean) =>
  volume ? 'volume-' + i + '.tar' : 'image-' + i + '.tgz';
const sha = /^[a-f0-9]{64}$/;
export function recoveryKey(input: unknown) {
  check(typeof input === 'string' && sha.test(input), '请输入备份包的 64 位十六进制恢复密钥');
  return Buffer.from(input, 'hex');
}
function header(key: Buffer, dataKey: Buffer, nonce: Buffer) {
  const iv = randomBytes(12),
    cipher = createCipheriv('aes-256-gcm', key, iv);
  cipher.setAAD(magic);
  const wrapped = Buffer.concat([cipher.update(dataKey), cipher.final()]);
  return Buffer.concat([magic, iv, wrapped, cipher.getAuthTag(), nonce]);
}
async function unlock(path: string, key: Buffer) {
  const f = await open(path, 'r');
  try {
    const h = Buffer.alloc(headerLength);
    check(
      (await f.read(h, 0, h.length, 0)).bytesRead === h.length && h.subarray(0, 8).equals(magic),
      '备份包格式或版本不支持',
    );
    const size = (await f.stat()).size;
    check(size > headerLength + 16 && size <= maxPackage + 4096, '备份包长度无效');
    const cipher = createDecipheriv('aes-256-gcm', key, h.subarray(8, 20));
    cipher.setAAD(magic);
    cipher.setAuthTag(h.subarray(52, 68));
    let dataKey: Buffer;
    try {
      dataKey = Buffer.concat([cipher.update(h.subarray(20, 52)), cipher.final()]);
    } catch {
      throw new TransferError('恢复密钥不匹配或包头已损坏');
    }
    const tag = Buffer.alloc(16);
    await f.read(tag, 0, 16, size - 16);
    return { dataKey, nonce: h.subarray(68), size, tag };
  } finally {
    await f.close();
  }
}
export async function rewrap(path: string, from: Buffer, to: Buffer) {
  const { dataKey, nonce } = await unlock(path, from);
  const h = header(to, dataKey, nonce);
  return Readable.from(
    (async function* () {
      yield h;
      yield* createReadStream(path, { start: headerLength });
    })(),
  );
}
function receipts(m: Manifest) {
  return [...m.images, ...m.volumes].flatMap((x) => (x.archive ? [x.archive] : []));
}
type ComposeSource = {
  containers: Pick<Manifest['containers'][number], 'name' | 'image' | 'ports' | 'mounts'>[];
  volumes: Pick<Manifest['volumes'][number], 'name'>[];
};
export function compose(m: ComposeSource) {
  return JSON.stringify(
    {
      services: Object.fromEntries(
        m.containers.map((c) => [
          c.name,
          {
            image: c.image,
            ports: c.ports.map((p) => ({
              target: Number(p.port.split('/')[0]),
              published: p.host,
              protocol: p.port.split('/')[1],
              ...(p.ip && { host_ip: p.ip }),
            })),
            volumes: c.mounts.map((v) => ({
              type: v.kind === 'tmpfs' ? 'tmpfs' : v.kind === 'bind' ? 'bind' : 'volume',
              target: v.target,
              ...(v.kind !== 'tmpfs' && {
                source: v.kind === 'bind' ? 'REQUIRES_TARGET_MAPPING' : v.source,
              }),
              read_only: !v.rw,
            })),
          },
        ]),
      ),
      volumes: Object.fromEntries(m.volumes.map((v) => [v.name, { external: true }])),
    },
    null,
    2,
  );
}
export async function seal(
  directory: string,
  m: Manifest,
  output: string,
  key: Buffer,
  signal: AbortSignal,
) {
  const signing = process.env.VEYOPS_APP_SIGNING_KEY;
  const signature = signing
    ? sign(null, Buffer.from(hash(m)), signing.replace(/\\n/g, '\n')).toString('base64')
    : undefined;
  await writeFile(join(directory, 'manifest.json'), JSON.stringify({ manifest: m, signature }), {
    mode: 0o600,
    flag: 'wx',
  });
  await writeFile(join(directory, 'compose.yaml'), compose(m), { mode: 0o600, flag: 'wx' });
  const dataKey = randomBytes(32),
    nonce = randomBytes(12),
    cipher = createCipheriv('aes-256-gcm', dataKey, nonce);
  const tar = pack();
  const encrypted = pipeline(tar, meter(maxPackage), cipher, { signal });
  const writing = pipeline(
    Readable.from(
      (async function* () {
        yield header(key, dataKey, nonce);
        yield* cipher;
        yield cipher.getAuthTag();
      })(),
    ),
    createWriteStream(output, { flags: 'wx', mode: 0o600 }),
    { signal },
  );
  const packing = (async () => {
    for (const name of ['manifest.json', 'compose.yaml', ...receipts(m).map((f) => f.file)]) {
      const file = join(directory, name),
        size = (await stat(file)).size;
      await pipeline(createReadStream(file), tar.entry({ name, size, type: 'file' }), { signal });
    }
    tar.finalize();
  })();
  try {
    await Promise.all([encrypted, writing, packing]);
  } catch (e) {
    tar.destroy();
    cipher.destroy();
    await Promise.allSettled([encrypted, writing, packing]);
    throw e;
  }
}
export function validateManifest(m: Manifest) {
  check(
    m?.version === 1 &&
      typeof m.engine === 'string' &&
      m.engine.length > 0 &&
      Array.isArray(m.containers) &&
      m.containers.length > 0 &&
      m.containers.length <= 20 &&
      Array.isArray(m.images) &&
      m.images.length <= 20 &&
      Array.isArray(m.volumes) &&
      m.volumes.length <= 64 &&
      Array.isArray(m.networks) &&
      m.networks.length <= 64,
    '备份清单格式或资源数量不支持',
  );
  const unique = (xs: string[]) => new Set(xs).size === xs.length;
  check(
    unique(m.containers.map((c) => c.name)) &&
      unique(m.images.map((i) => i.id)) &&
      unique(m.volumes.map((v) => v.name)) &&
      unique(m.networks.map((n) => n.name)),
    '清单资源重名',
  );
  for (const [i, img] of m.images.entries()) {
    check(
      imageId.test(img.id) &&
        /^linux\/[a-z0-9_]+(?:\/[a-z0-9.]+)?$/.test(img.platform) &&
        (!img.archive || img.archive.file === bundleName(i, false)),
      '镜像声明无效',
    );
  }
  for (const [i, v] of m.volumes.entries()) {
    check(
      objectName.test(v.name) &&
        typeof v.driver === 'string' &&
        Array.isArray(v.writers) &&
        v.writers.every((s) => typeof s === 'string') &&
        !!v.tree === !!v.archive &&
        (!v.archive ||
          (v.driver === 'local' &&
            v.copyable === true &&
            v.archive.file === bundleName(i, true) &&
            sha.test(v.tree!.digest))),
      '卷数据声明无效',
    );
  }
  for (const n of m.networks)
    check(
      objectName.test(n.name) &&
        n.name !== 'host' &&
        (n.driver === 'bridge' || (n.name === 'none' && n.driver === 'null')) &&
        typeof n.internal === 'boolean',
      '网络声明无效',
    );
  for (const c of m.containers) {
    check(
      objectName.test(c.name) &&
        sha.test(c.id) &&
        m.images.some((i) => i.id === c.image) &&
        c.config &&
        hash(c.config) === hash(portableConfig(c.config)) &&
        typeof c.running === 'boolean' &&
        typeof c.readonlyRoot === 'boolean',
      '容器配置无效',
    );
    const labels = c.config.Labels ?? {};
    check(
      typeof labels === 'object' &&
        !Array.isArray(labels) &&
        Object.values(labels).every((l) => typeof l === 'string') &&
        hash(labels) === hash(safeLabels(labels as Record<string, string>)),
      '容器标签无效',
    );
    check(
      Array.isArray(c.networks) &&
        c.networks.length > 0 &&
        c.networks.every(
          (n) =>
            m.networks.some((v) => v.name === n.name) &&
            Array.isArray(n.aliases) &&
            n.aliases.every((s) => typeof s === 'string' && objectName.test(s)),
        ),
      '容器网络无效',
    );
    check(
      Array.isArray(c.ports) &&
        c.ports.every(
          (p) =>
            portKey.test(p.port) &&
            Number(p.port.split('/')[0]) <= 65535 &&
            /^\d{1,5}$/.test(p.host) &&
            Number(p.host) > 0 &&
            Number(p.host) <= 65535 &&
            (p.ip === '' || isIP(p.ip)),
        ),
      '端口配置无效',
    );
    check(
      Array.isArray(c.mounts) &&
        unique(c.mounts.map((v) => v.target)) &&
        c.mounts.every(
          (v) =>
            safePath(v.target) &&
            typeof v.rw === 'boolean' &&
            (['named', 'anonymous'].includes(v.kind)
              ? m.volumes.some((s) => s.name === v.source)
              : v.kind === 'bind'
                ? safePath(v.source)
                : v.kind === 'tmpfs' && v.source === ''),
        ),
      '挂载配置无效',
    );
    check(
      c.restart &&
        ['', 'no', 'always', 'unless-stopped', 'on-failure'].includes(c.restart.Name) &&
        Number.isSafeInteger(c.restart.MaximumRetryCount) &&
        c.restart.MaximumRetryCount >= 0,
      '重启策略无效',
    );
  }
  const files = receipts(m);
  check(
    unique(files.map((f) => f.file)) &&
      files.every(
        (f) =>
          sha.test(f.sha256) && Number.isSafeInteger(f.bytes) && f.bytes > 0 && f.bytes <= maxFile,
      ),
    '文件校验清单无效',
  );
}
export async function unpack(path: string, key: Buffer, directory: string, signal: AbortSignal) {
  const { dataKey, nonce, tag, size } = await unlock(path, key),
    cipher = createDecipheriv('aes-256-gcm', dataKey, nonce);
  cipher.setAuthTag(tag);
  const tar = extract(),
    received = new Map<string, FileReceipt>();
  tar.on('entry', (h, stream, next) => {
    void (async () => {
      check(
        h.type === 'file' &&
          allowed.test(h.name) &&
          !received.has(h.name) &&
          received.size < 90 &&
          h.size <= (['manifest.json', 'compose.yaml'].includes(h.name) ? 2 * 1024 ** 2 : maxFile),
        '备份包含重复、越界或超限条目',
      );
      const info = await saveStream(stream, join(directory, h.name), h.size, signal);
      check(info.bytes === h.size, '备份文件截断');
      received.set(h.name, { file: h.name, ...info });
    })().then(next, (e) => tar.destroy(e));
  });
  try {
    await pipeline(
      createReadStream(path, { start: headerLength, end: size - 17 }),
      cipher,
      meter(maxPackage),
      tar,
      { signal },
    );
  } catch {
    throw new TransferError('备份包解密或归档校验失败');
  }
  const { manifest, signature } = JSON.parse(
    await readFile(join(directory, 'manifest.json'), 'utf8'),
  ) as { manifest: Manifest; signature?: string };
  validateManifest(manifest);
  const trust = process.env.VEYOPS_APP_TRUSTED_KEY,
    requireSignature = process.env.VEYOPS_APP_REQUIRE_SIGNATURE === '1';
  let signatureState = signature ? '未配置信任公钥' : '未签名';
  if (signature && trust) {
    check(
      verify(
        null,
        Buffer.from(hash(manifest)),
        createPublicKey(trust.replace(/\\n/g, '\n')),
        Buffer.from(signature, 'base64'),
      ),
      '备份签名校验失败',
    );
    signatureState = '已验证';
  }
  check(!requireSignature || signatureState === '已验证', '本平台要求可信签名');
  check(
    received.get('compose.yaml')?.bytes === Buffer.byteLength(compose(manifest)) &&
      (await readFile(join(directory, 'compose.yaml'), 'utf8')) === compose(manifest) &&
      received.size === 2 + receipts(manifest).length,
    '包内容与清单不一致',
  );
  for (const f of receipts(manifest))
    check(hash(received.get(f.file) ?? null) === hash(f), '文件摘要不符：' + f.file);
  for (const v of manifest.volumes)
    if (v.archive) {
      const tree = await treeReceipt(createReadStream(join(directory, v.archive.file)), signal);
      check(hash(tree) === hash(v.tree), '卷文件校验失败：' + v.name);
    }
  for (const img of manifest.images)
    if (img.archive) {
      const tmp = join(directory, 'image.raw');
      try {
        await pipeline(
          createReadStream(join(directory, img.archive.file)),
          createGunzip(),
          meter(maxFile * 2),
          createWriteStream(tmp, { flags: 'wx', mode: 0o600 }),
          { signal },
        );
        const items = await inspectDockerSave(tmp);
        check(
          items.length === 1 &&
            items[0].imageId === img.id &&
            [items[0].os, items[0].architecture, items[0].variant].filter(Boolean).join('/') ===
              img.platform,
          '离线镜像内容、身份或平台不匹配',
        );
      } finally {
        await rm(tmp, { force: true });
      }
    }
  return { manifest, signatureState };
}
