import { Transform, Readable, type Writable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { createGzip } from 'node:zlib';
import { createHash } from 'node:crypto';
import { DockerEngine, EngineError, readBytes } from './engine';
export interface ImageInspect {
  Id: string;
  Os: string;
  Architecture: string;
  Variant?: string;
  RepoTags?: string[] | null;
  RepoDigests?: string[] | null;
}
export function inspectedPlatform(image: ImageInspect) {
  return [image.Os, image.Architecture, image.Variant].filter(Boolean).join('/');
}

export function supportsPlatform(host: string, wanted: string) {
  const [os, arch, variant] = wanted.split('/');
  const [hostOs, hostArch, hostVariant] = host.split('/');
  if (os !== hostOs || arch !== hostArch) return false;
  if (!variant || variant === hostVariant) return true;
  if (arch === 'arm64')
    return (
      ['v8', 'v8.0'].includes(variant) && (!hostVariant || ['v8', 'v8.0'].includes(hostVariant))
    );
  return arch === 'amd64' && variant === 'v1' && !hostVariant;
}

export async function inspectImage(engine: DockerEngine, reference: string) {
  try {
    return await engine.json<ImageInspect>('/images/' + encodeURIComponent(reference) + '/json');
  } catch (error) {
    if (error instanceof EngineError && error.status === 404) return undefined;
    throw error;
  }
}
export async function tagImage(engine: DockerEngine, id: string, reference: string) {
  const colon = reference.lastIndexOf(':');
  const withTag = colon > reference.lastIndexOf('/');
  const query = new URLSearchParams({
    repo: withTag ? reference.slice(0, colon) : reference,
    tag: withTag ? reference.slice(colon + 1) : 'latest',
  });
  await readBytes(
    await engine.stream('/images/' + encodeURIComponent(id) + '/tag?' + query, 'POST'),
  );
}
export async function imageUsers(engine: DockerEngine, id: string) {
  const filters = new URLSearchParams({ all: '1', filters: JSON.stringify({ ancestor: [id] }) });
  return engine.json<Array<{ Id: string }>>('/containers/json?' + filters);
}
export async function removeImage(engine: DockerEngine, id: string) {
  await readBytes(
    await engine.stream('/images/' + encodeURIComponent(id) + '?force=0&noprune=1', 'DELETE'),
  );
}

export async function imageProgress(
  engine: DockerEngine,
  path: string,
  auth: string,
  tag?: string,
) {
  const stream = await engine.stream(path, 'POST', undefined, { 'X-Registry-Auth': auth });
  return consumeImageProgress(stream, tag);
}

export async function pushImage(
  engine: DockerEngine,
  repository: string,
  tag: string,
  auth: string,
) {
  const digest = await imageProgress(
    engine,
    '/images/' + encodeURIComponent(repository) + '/push?' + new URLSearchParams({ tag }),
    auth,
    tag,
  );
  if (!digest) throw Error('Registry推送未返回本次标签的唯一镜像Digest');
  return digest;
}

export async function verifyPushedTag(
  engine: DockerEngine,
  reference: string,
  digest: string,
  auth: string,
) {
  let reported: string | undefined;
  try {
    const stream = await engine.stream(
      '/distribution/' + encodeURIComponent(reference) + '/json',
      'GET',
      undefined,
      { 'X-Registry-Auth': auth },
    );
    const manifest = JSON.parse((await readBytes(stream)).toString('utf8'));
    reported = manifest?.Descriptor?.digest;
  } catch {
    throw Error('镜像已推送，无法从仓库复核标签。请核对 ' + reference + ' 与 ' + digest);
  }
  if (reported !== digest)
    throw Error('镜像已推送，远端标签未指向本次摘要。请核对 ' + reference + ' 与 ' + digest);
}

// Moby uses base64.URLEncoding for both registry headers, including trailing '='.
export function encodeRegistryHeader(value: object) {
  return Buffer.from(JSON.stringify(value))
    .toString('base64')
    .replaceAll('+', '-')
    .replaceAll('/', '_');
}

export function registryAuthHeader(
  serveraddress: string,
  secret?: { username?: string; password?: string } | null,
) {
  if (!secret) return encodeRegistryHeader({});
  const { username, password } = secret;
  if (!username || !password || username.includes(':') || username.length + password.length > 4096)
    throw Error('镜像仓库凭据无效');
  return encodeRegistryHeader({ username, password, serveraddress });
}

export async function registryClientConfig(
  engine: DockerEngine,
  address: string,
  secret: { username: string; password: string },
) {
  registryAuthHeader(address, secret);
  const response = await engine.stream(
    '/auth',
    'POST',
    Readable.from([
      Buffer.from(
        JSON.stringify({
          username: secret.username,
          password: secret.password,
          serveraddress: address,
        }),
      ),
    ]),
    { 'Content-Type': 'application/json' },
  );
  const { Status, IdentityToken } = JSON.parse(
    (await readBytes(response, 1024 * 1024)).toString('utf8'),
  );
  if (!Status || (IdentityToken && typeof IdentityToken !== 'string'))
    throw Error('Registry 凭据未通过验证');
  const key = ['docker.io', 'index.docker.io', 'registry-1.docker.io'].includes(address)
    ? 'https://index.docker.io/v1/'
    : address;
  const entry = IdentityToken
    ? { identitytoken: IdentityToken }
    : { auth: Buffer.from(secret.username + ':' + secret.password).toString('base64') };
  return JSON.stringify({ auths: { [key]: entry } });
}

export async function loadImage(engine: DockerEngine, body: Readable) {
  await consumeImageProgress(
    await engine.stream('/images/load?quiet=1', 'POST', body, {
      'Content-Type': 'application/x-tar',
    }),
  );
}

export async function consumeImageProgress(stream: Readable, tag?: string) {
  const decoder = new TextDecoder();
  let pending = '',
    digest: string | undefined;
  function event(line: string) {
    if (!line.trim()) return;
    if (line.length > 1024 * 1024) throw Error('Docker 进度事件超过大小限制');
    const row = JSON.parse(line);
    if (row.error || row.errorDetail?.message)
      throw Error('Docker 镜像操作失败，请核对仓库权限与镜像引用');
    if (
      typeof row.aux?.Digest === 'string' &&
      /^sha256:[a-f0-9]{64}$/.test(row.aux.Digest) &&
      (!tag || !row.aux.Tag || tag === row.aux.Tag)
    ) {
      if (digest && digest !== row.aux.Digest) throw Error('Registry 返回多个镜像 Digest');
      digest = row.aux.Digest;
    }
  }
  for await (const chunk of stream) {
    const lines = (pending + decoder.decode(chunk, { stream: true })).split('\n');
    pending = lines.pop()!;
    for (const line of lines) event(line);
    if (pending.length > 1024 * 1024) throw Error('Docker 进度事件超过大小限制');
  }
  event(pending + decoder.decode());
  return digest;
}

export async function enginePlatform(engine: DockerEngine) {
  const { Os, Arch } = await engine.json<{ Os: string; Arch: string }>('/version');
  if (!/^[a-z0-9_]+$/.test(Os) || !/^[a-z0-9_]+$/.test(Arch)) throw Error('Docker 平台信息无效');
  if (Arch === 'arm') {
    const { Architecture } = await engine.json<{ Architecture: string }>('/info');
    const variant = /^armv([5-8])/.exec(Architecture)?.[1];
    if (variant) return Os + '/' + Arch + '/v' + variant;
  }
  return Os + '/' + Arch;
}

export async function saveImageArchive(
  engine: DockerEngine,
  reference: string,
  output: () => Writable,
  limit: number,
) {
  const data = await engine.stream('/images/' + encodeURIComponent(reference) + '/get');
  const hash = createHash('sha256');
  let sizeBytes = 0;
  const meter = new Transform({
    transform(chunk: Buffer, _encoding, done) {
      sizeBytes += chunk.length;
      if (sizeBytes > limit) {
        done(Error('压缩镜像归档超过大小限制'));
        return;
      }
      hash.update(chunk);
      done(null, chunk);
    },
  });
  await pipeline(data, createGzip({ level: 1 }), meter, output(), { signal: engine.signal });
  return { checksum: hash.digest('hex'), sizeBytes };
}
