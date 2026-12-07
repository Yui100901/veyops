import { BadRequestException } from '@nestjs/common';
import { createHash } from 'node:crypto';
import { open, type FileHandle } from 'node:fs/promises';
import { Readable, Transform, Writable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { createGunzip } from 'node:zlib';
import { imageReference } from './image-operation.dto';

export interface ArchivedImage {
  imageId: string;
  tags: string[];
  os: string;
  architecture: string;
  variant?: string;
  platform: string;
}

export const maxExpandedArchiveBytes = 8 * 1024 ** 3;
const blockSize = 512;
const hex = /^[a-f0-9]{64}$/;
const sha = /^sha256:[a-f0-9]{64}$/;
const metadataLimit = 4 * 1024 ** 2;
type Member = { start: number; size: number };
type Members = Map<string, Member>;

function invalid(message: string): never {
  throw new BadRequestException(message);
}

function record(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) invalid('镜像清单格式无效');
  return value as Record<string, unknown>;
}

function list(value: unknown, max: number): unknown[] {
  if (!Array.isArray(value) || value.length > max) invalid('镜像清单项目数或格式无效');
  return value;
}

async function read(file: FileHandle, start: number, size: number): Promise<Buffer> {
  const buffer = Buffer.allocUnsafe(size);
  for (let offset = 0; offset < size;) {
    const result = await file.read(buffer, offset, size - offset, start + offset);
    if (!result.bytesRead) invalid('镜像归档不完整');
    offset += result.bytesRead;
  }
  return buffer;
}

function tarText(buf: Buffer) {
  const end = buf.indexOf(0);
  if (end !== -1 && buf.subarray(end).some((x) => x !== 0)) invalid('tar 文件头无效');
  return buf.toString('utf8', 0, end === -1 ? buf.length : end);
}

function tarNumber(field: Buffer) {
  if (field.some((byte) => byte > 127)) invalid('不支持此 tar 数值编码');
  const value = field
    .toString('ascii')
    .replace(/[\x00 ]+$/, '')
    .trimStart();
  if (!/^[0-7]+$/.test(value)) invalid('tar 数值字段无效');
  return Number.parseInt(value, 8);
}

function safeName(value: unknown) {
  if (typeof value !== 'string' || value.length > 512 || /[\\:\x00-\x1f\x7f]/.test(value))
    invalid('tar 中包含无效路径');
  const name = value.replace(/^(?:\.\/)+/, '').replace(/\/$/, '');
  if (name.split('/').some((part) => !part || part === '.' || part === '..'))
    invalid('tar 中包含越界或无效路径');
  return name;
}

// Docker may attach PAX timestamps. Unknown extensions (notably sparse files
// and size overrides) change the meaning of the following header.
function paxPath(data: Buffer) {
  let name: string | undefined;
  for (let offset = 0; offset < data.length;) {
    const space = data.indexOf(32, offset);
    if (space <= offset || space - offset > 8) invalid('PAX 文件头无效');
    const len = Number(data.toString('ascii', offset, space));
    const end = offset + len;
    if (!Number.isSafeInteger(len) || end <= space + 2 || end > data.length || data[end - 1] !== 10)
      invalid('PAX 文件头长度无效');
    const kv = data.toString('utf8', space + 1, end - 1);
    const eq = kv.indexOf('=');
    const key = kv.slice(0, eq);
    if (key === 'path' && name === undefined) name = safeName(kv.slice(eq + 1));
    else if (!['mtime', 'atime', 'ctime', 'uid', 'gid', 'uname', 'gname'].includes(key))
      invalid('不支持此 tar 扩展字段');
    offset = end;
  }
  return name;
}

async function tarMembers(file: FileHandle) {
  const size = (await file.stat()).size;
  if (size > maxExpandedArchiveBytes || size < 1024 || size % blockSize)
    invalid('镜像 tar 大小无效或已截断');
  const members: Members = new Map();
  const seen = new Set<string>();
  let nextName: string | undefined;
  let extended = false;
  let count = 0;
  for (let pos = 0; pos < size;) {
    const header = await read(file, pos, blockSize);
    if (header.every((x) => x === 0)) {
      if (extended || size - pos < 1024) invalid('tar 结束标记不完整');
      for (; pos < size; pos += 64 * 1024) {
        if ((await read(file, pos, Math.min(size - pos, 64 * 1024))).some((x) => x !== 0))
          invalid('tar 结束标记后包含附加内容');
      }
      return members;
    }
    if (++count > 20000) invalid('tar 文件数超出上限');
    const checksum = tarNumber(header.subarray(148, 156));
    const sum = header.reduce((n, b, i) => n + (i >= 148 && i < 156 ? 32 : b), 0);
    if (checksum !== sum) invalid('tar 文件头校验失败');
    const prefix = header[262] === 0 ? tarText(header.subarray(345, 500)) : '';
    const base = tarText(header.subarray(0, 100));
    const rawName = (prefix ? prefix + '/' : '') + base;
    const type = header[156];
    const length = tarNumber(header.subarray(124, 136));
    const start = pos + blockSize;
    pos = start + Math.ceil(length / blockSize) * blockSize;
    if (pos > size) invalid('tar 文件内容已截断');
    if (type === 120) {
      safeName(rawName);
      if (extended || length > 65536) invalid('PAX 文件头无效');
      nextName = paxPath(await read(file, start, length));
      extended = true;
      continue;
    }
    if (![0, 48, 53].includes(type)) invalid('镜像 tar 仅支持普通文件和目录');
    const isDirectory = type === 53;
    if (isDirectory && length !== 0) invalid('tar 目录大小无效');
    const name = nextName ?? rawName;
    extended = false;
    nextName = undefined;
    if (isDirectory && (name === './' || name === '.')) continue;
    const key = safeName(name);
    if (seen.has(key)) invalid('tar 包含重复路径');
    seen.add(key);
    if (!isDirectory) members.set(key, { start, size: length });
  }
  invalid('tar 缺少结束标记');
}

function parseJson(data: Buffer) {
  let text: string;
  let value: unknown;
  try {
    text = new TextDecoder('utf-8', { fatal: true }).decode(data);
    value = JSON.parse(text);
  } catch {
    invalid('镜像清单 JSON 无效');
  }
  // JSON.parse keeps the last duplicate key. Go's JSON decoder can merge two
  // objects under such a key, which could introduce an unreviewed tag.
  const stack: (Set<string> | undefined)[] = [];
  const tokens = /"(?:[^"\\]|\\.)*"\s*:?|[[\]{}]/g;
  for (const [token] of text.matchAll(tokens)) {
    if (token === '{' || token === '[') {
      if (stack.length >= 128) invalid('镜像清单嵌套过深');
      stack.push(token === '{' ? new Set() : undefined);
    } else if (token === '}' || token === ']') stack.pop();
    else if (token.endsWith(':')) {
      const key: string = JSON.parse(token.slice(0, -1));
      const keys = stack.at(-1)!;
      if (keys.has(key)) invalid('镜像清单包含重复字段');
      keys.add(key);
    }
  }
  return value;
}

function getMember(members: Members, name: string) {
  return members.get(name) ?? invalid('镜像归档缺少清单引用的文件');
}

function digest(data: Buffer) {
  return 'sha256:' + createHash('sha256').update(data).digest('hex');
}

function checkFields(obj: Record<string, unknown>, names: string[]) {
  // Docker's Go decoder matches fields case-insensitively. Reject ambiguous
  // casing so both readers interpret the same tags, identities and layers.
  for (const key of Object.keys(obj)) {
    if (names.some((name) => name !== key && name.toLowerCase() === key.toLowerCase()))
      invalid('镜像清单包含歧义字段');
  }
}

function metadataReader(file: FileHandle, members: Members) {
  let remaining = 16 * 1024 ** 2;
  return (name: string) => {
    const member = getMember(members, name);
    remaining -= member.size;
    if (remaining < 0 || member.size > metadataLimit) invalid('镜像清单文件超出大小上限');
    return read(file, member.start, member.size);
  };
}

async function* memberChunks(file: FileHandle, { start, size }: Member) {
  const end = start + size;
  for (let pos = start; pos < end; pos += 64 * 1024) {
    yield await read(file, pos, Math.min(64 * 1024, end - pos));
  }
}

async function layerHashes(file: FileHandle, member: Member, budget: { remaining: number }) {
  if (member.size < 2) invalid('镜像层为空或已损坏');
  const compressed = (await read(file, member.start, 2)).equals(Buffer.from([0x1f, 0x8b]));
  const raw = createHash('sha256');
  const diff = createHash('sha256');
  const source = Readable.from(memberChunks(file, member), { objectMode: false });
  const hashRaw = new Transform({
    transform(chunk: Buffer, _enc, cb) {
      raw.update(chunk);
      cb(null, chunk);
    },
  });
  const hashLayer = new Writable({
    write(chunk: Buffer, _enc, cb) {
      budget.remaining -= chunk.length;
      if (budget.remaining < 0) return cb(new BadRequestException('镜像层解压大小超出上限'));
      diff.update(chunk);
      cb();
    },
  });
  try {
    if (compressed) await pipeline(source, hashRaw, createGunzip(), hashLayer);
    else await pipeline(source, hashRaw, hashLayer);
  } catch (error) {
    if (error instanceof BadRequestException) throw error;
    invalid('镜像层损坏或压缩格式不支持');
  }
  return { diff: 'sha256:' + diff.digest('hex'), raw: 'sha256:' + raw.digest('hex') };
}

function platformField(value: unknown) {
  if (typeof value !== 'string' || !/^[a-z0-9][a-z0-9_.-]{0,31}$/.test(value))
    invalid('镜像缺少有效的操作系统或架构');
  return value;
}

function canonicalTag(value: unknown) {
  if (typeof value !== 'string') invalid('镜像标签无效');
  const parsed = imageReference(value);
  if (parsed.digest || !parsed.tag) invalid('归档中的镜像引用必须为带标签的仓库名称');
  return parsed.canonical;
}

interface ImageEntry {
  image: ArchivedImage;
  layers: string[];
  names: Set<string>;
}

async function checkIndexes(
  metadata: ReturnType<typeof metadataReader>,
  members: Members,
  entries: Map<string, ImageEntry>,
) {
  const byTag = new Map<string, ImageEntry>();
  for (const entry of entries.values()) for (const tag of entry.names) byTag.set(tag, entry);

  if (members.has('repositories')) {
    const repos = record(parseJson(await metadata('repositories')));
    for (const [repo, tags] of Object.entries(repos)) {
      for (const [tag, layer] of Object.entries(record(tags))) {
        const entry = byTag.get(canonicalTag(repo + ':' + tag));
        const top = entry?.layers.at(-1);
        if (
          typeof layer !== 'string' ||
          !hex.test(layer) ||
          (top !== 'blobs/sha256/' + layer && top !== layer + '/layer.tar')
        )
          invalid('repositories 标签与 Docker 镜像清单不一致');
      }
    }
  }
  if (!members.has('index.json') && !members.has('oci-layout')) return;
  const idx = record(parseJson(await metadata('index.json')));
  const layout = record(parseJson(await metadata('oci-layout')));
  if (layout.imageLayoutVersion !== '1.0.0' || idx.schemaVersion !== 2)
    invalid('不支持此 OCI 镜像清单版本');
  checkFields(idx, ['schemaVersion', 'manifests']);
  const found = new Set<string>();
  const ociTags = new Set<string>();
  const manifests = new Map<string, Record<string, unknown>>();
  for (const value of list(idx.manifests, 1024)) {
    const desc = record(value);
    checkFields(desc, ['mediaType', 'digest', 'annotations', 'size']);
    if (
      ![
        'application/vnd.oci.image.manifest.v1+json',
        'application/vnd.docker.distribution.manifest.v2+json',
      ].includes(String(desc.mediaType))
    )
      invalid('请按单一目标平台导出 Docker 镜像；暂不支持嵌套的 OCI 镜像索引');
    if (typeof desc.digest !== 'string' || !sha.test(desc.digest)) invalid('OCI 镜像摘要无效');
    let mf = manifests.get(desc.digest);
    if (!mf) {
      const data = await metadata('blobs/sha256/' + desc.digest.slice(7));
      if (data.length !== desc.size || digest(data) !== desc.digest)
        invalid('OCI 镜像清单校验失败');
      mf = record(parseJson(data));
      checkFields(mf, ['config', 'layers', 'schemaVersion']);
      manifests.set(desc.digest, mf);
    }
    const config = record(mf.config);
    checkFields(config, ['digest']);
    const id = config.digest;
    const entry = typeof id === 'string' && entries.get(id);
    if (!entry || mf.schemaVersion !== 2) invalid('OCI 索引中包含 Docker 清单以外的镜像');
    found.add(entry.image.imageId);
    const layers = list(mf.layers ?? [], 512);
    if (
      layers.length !== entry.layers.length ||
      layers.some((v, i) => {
        const layer = record(v);
        checkFields(layer, ['digest']);
        return (
          typeof layer.digest !== 'string' ||
          !sha.test(layer.digest) ||
          'blobs/sha256/' + layer.digest.slice(7) !== entry.layers[i]
        );
      })
    )
      invalid('OCI 镜像层与 Docker 清单不一致');
    const annotations = record(desc.annotations ?? {});
    const full = annotations['io.containerd.image.name'];
    const ref = annotations['org.opencontainers.image.ref.name'];
    if (full !== undefined || ref !== undefined) {
      const name = canonicalTag(full ?? ref);
      if (
        !entry.names.has(name) ||
        (full !== undefined &&
          ref !== undefined &&
          ref !== imageReference(String(full)).tag &&
          ref !== full)
      )
        invalid('OCI 标签与 Docker 镜像清单不一致');
      ociTags.add(name);
    }
  }
  if (found.size !== entries.size || [...byTag.keys()].some((tag) => !ociTags.has(tag)))
    invalid('OCI 索引与 Docker 镜像清单不一致');
}

/** Inspect regular members in place. Archive-supplied paths never reach the filesystem. */
export async function inspectDockerSave(filePath: string): Promise<ArchivedImage[]> {
  const file = await open(filePath, 'r');
  try {
    const members = await tarMembers(file);
    const metadata = metadataReader(file, members);
    if (!members.has('manifest.json'))
      invalid('归档缺少 manifest.json，请使用 docker image save 导出镜像');
    const manifest = list(parseJson(await metadata('manifest.json')), 100);
    if (!manifest.length) invalid('归档中没有镜像');
    const entries = new Map<string, ImageEntry>();
    const assigned = new Map<string, string>();
    const hashes = new Map<string, { raw: string; diff: string }>();
    const budget = { remaining: maxExpandedArchiveBytes };
    for (const item of manifest) {
      const spec = record(item);
      checkFields(spec, ['Config', 'RepoTags', 'Layers', 'LayerSources', 'Parent']);
      const configName = safeName(spec.Config);
      const data = await metadata(configName);
      const id = digest(data);
      const hash = id.slice(7);
      if (configName !== hash + '.json' && configName !== 'blobs/sha256/' + hash)
        invalid('镜像配置内容与 Image ID 不一致');
      const cfg = record(parseJson(data));
      checkFields(cfg, ['os', 'architecture', 'variant', 'rootfs']);
      const os = platformField(cfg.os);
      const architecture = platformField(cfg.architecture);
      const variant =
        cfg.variant === undefined || cfg.variant === '' ? undefined : platformField(cfg.variant);
      const fs = record(cfg.rootfs);
      checkFields(fs, ['type', 'diff_ids']);
      const diffs = list(fs.diff_ids ?? [], 512);
      const layers = list(spec.Layers ?? [], 512).map(safeName);
      if (fs.type !== 'layers' || diffs.length !== layers.length)
        invalid('清单与镜像配置的层数不一致');
      for (const [index, name] of layers.entries()) {
        let sums = hashes.get(name);
        if (!sums) {
          sums = await layerHashes(file, getMember(members, name), budget);
          hashes.set(name, sums);
        }
        if (
          sums.diff !== diffs[index] ||
          (name.startsWith('blobs/') && name !== 'blobs/sha256/' + sums.raw.slice(7))
        )
          invalid('镜像层内容与 SHA-256 摘要不一致');
      }
      let entry = entries.get(id);
      if (entry && JSON.stringify(entry.layers) !== JSON.stringify(layers))
        invalid('同一镜像的归档层引用不一致');
      if (!entry) {
        const platform = [os, architecture, variant].filter(Boolean).join('/');
        entry = {
          image: { imageId: id, tags: [], os, architecture, variant, platform },
          layers,
          names: new Set(),
        };
        entries.set(id, entry);
      }
      for (const tag of list(spec.RepoTags ?? [], 256)) {
        const name = canonicalTag(tag);
        if (assigned.has(name) && assigned.get(name) !== id) invalid('同一标签指向多个镜像');
        assigned.set(name, id);
        if (!entry.names.has(name)) entry.image.tags.push(tag as string);
        entry.names.add(name);
      }
      if (assigned.size > 1024) invalid('归档镜像标签过多');
    }
    await checkIndexes(metadata, members, entries);
    return [...entries.values()].map((entry) => entry.image);
  } finally {
    await file.close();
  }
}
