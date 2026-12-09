import type { Readable } from 'node:stream';
import { DockerEngine, EngineError, readBytes } from './engine';
export interface ImageInspect {
  Id: string;
  Os: string;
  Architecture: string;
  Variant?: string;
  RepoTags?: string[] | null;
  RepoDigests?: string[] | null;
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

export async function imageProgress(engine: DockerEngine, path: string, auth: string) {
  const stream = await engine.stream(path, 'POST', undefined, { 'X-Registry-Auth': auth });
  return consumeImageProgress(stream);
}

export async function loadImage(engine: DockerEngine, body: Readable) {
  await consumeImageProgress(
    await engine.stream('/images/load?quiet=1', 'POST', body, {
      'Content-Type': 'application/x-tar',
    }),
  );
}

export async function consumeImageProgress(stream: Readable) {
  const decoder = new TextDecoder();
  let pending = '',
    digest: string | undefined;
  function event(line: string) {
    if (!line.trim()) return;
    if (line.length > 1024 * 1024) throw Error('Docker 进度事件超过大小限制');
    const row = JSON.parse(line);
    if (row.error || row.errorDetail?.message)
      throw Error('Docker 镜像操作失败，请核对仓库权限与镜像引用');
    if (typeof row.aux?.Digest === 'string' && /^sha256:[a-f0-9]{64}$/.test(row.aux.Digest))
      digest = row.aux.Digest;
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
