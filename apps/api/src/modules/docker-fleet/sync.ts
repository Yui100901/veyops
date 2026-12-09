import { BadRequestException } from '@nestjs/common';
import { readRegistryManifest } from '../registries/registry-connection';
import { DockerEngine } from '../../infrastructure/docker/engine';
import { DockerResources } from '../../infrastructure/docker/resources';
import {
  enginePlatform,
  inspectImage,
  inspectedPlatform,
  pushImage,
  registryAuthHeader,
  supportsPlatform,
  tagImage,
} from '../../infrastructure/docker/images';
export type Connection = { address: string; login?: { username: string; password: string } };
export function engineAddress(host: string) {
  return host === 'localhost' || /[.:]/.test(host) ? host : host + ':443';
}
export type Source = { repository: string; tag: string };
const sha = /^sha256:[0-9a-f]{64}$/,
  repo = /^[a-z0-9]+(?:[._-]+[a-z0-9]+)*(?:\/[a-z0-9]+(?:[._-]+[a-z0-9]+)*)*$/;
export function sources(list: string[]) {
  return [...new Set(list.map((s) => s.trim()))].map((s) => {
    const [repository, tag, ...rest] = s.split(':');
    if (
      !repo.test(repository) ||
      !tag ||
      !/^([a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})$/.test(tag) ||
      rest.length ||
      s.length > 250
    )
      throw new BadRequestException('请输入明确的库路径和标签，如 team/api:v1');
    return { repository, tag };
  });
}
export function destination(source: Source, prefix: string) {
  if (prefix && (!repo.test(prefix) || prefix.length > 100))
    throw new BadRequestException('目标命名前缀无效');
  const repository = [prefix, source.repository].filter(Boolean).join('/');
  if (repository.length > 250) throw new BadRequestException('目标库名过长');
  return { ...source, repository };
}
export async function resolveManifest(
  conn: Connection,
  source: Source,
  platform: string,
  signal: AbortSignal,
) {
  const get = (ref: string) =>
    readRegistryManifest(conn.address, source.repository, ref, conn.login, signal);
  const top = await get(source.tag);
  if (top === 'MISSING') return null;
  let raw = JSON.parse(top.bytes.toString()),
    digest = top.digest;
  const indexed = Array.isArray(raw.manifests);
  if (Array.isArray(raw.manifests)) {
    const matches = raw.manifests.filter(
      (v: { platform?: { os: string; architecture: string; variant?: string } }) =>
        v.platform &&
        supportsPlatform(
          platform,
          [v.platform.os, v.platform.architecture, v.platform.variant].filter(Boolean).join('/'),
        ),
    );
    if (matches.length !== 1 || !sha.test(matches[0].digest))
      throw Error('所选平台缺失或存在多个候选：' + platform);
    const child = await get(matches[0].digest);
    if (child === 'MISSING' || child.digest !== matches[0].digest) throw Error('平台清单摘要变化');
    raw = JSON.parse(child.bytes.toString());
    digest = child.digest;
  }
  if (raw.schemaVersion !== 2 || !sha.test(raw.config?.digest) || !Array.isArray(raw.layers))
    throw Error('不支持的镜像清单');
  return { index: top.digest, manifest: digest, config: String(raw.config.digest), indexed };
}
export interface SyncItem {
  source: Source;
  dest: Source;
  platform: string;
  index: string;
  manifest: string;
  config: string;
  previousLocal: string | null;
  previousRemote: string | null;
  engine: string;
  sourceAddress: string;
  targetAddress: string;
  push: boolean;
  replace: boolean;
}
export async function syncPreview(
  e: DockerEngine,
  from: Connection,
  to: Connection | undefined,
  source: Source,
  dest: Source,
  platform: string,
  replace: boolean,
  signal: AbortSignal,
) {
  const m = await resolveManifest(from, source, platform, signal);
  if (!m) throw Error('源标签不存在');
  if (!supportsPlatform(await enginePlatform(e), platform))
    throw Error('目标 Engine 不支持所选平台');
  if (!m.indexed) {
    const dist = await new DockerResources(e).distribution(
      engineAddress(from.address) + '/' + source.repository + '@' + m.manifest,
      registryAuthHeader(engineAddress(from.address), from.login),
    );
    if (
      dist.Descriptor?.digest !== m.manifest ||
      !dist.Platforms?.some((p) =>
        supportsPlatform(platform, [p.os, p.architecture, p.variant].filter(Boolean).join('/')),
      )
    )
      throw Error('源镜像平台不匹配或不可核验');
  }
  const address = to?.address ?? from.address,
    name = engineAddress(address) + '/' + dest.repository + ':' + dest.tag;
  const local = await inspectImage(e, name);
  const remote = to
    ? await readRegistryManifest(to.address, dest.repository, dest.tag, to.login, signal)
    : 'MISSING';
  const previousRemote = remote === 'MISSING' ? null : remote.digest;
  if (
    !replace &&
    ((local && ![m.config, m.manifest].includes(local.Id)) ||
      (previousRemote && previousRemote !== m.manifest))
  )
    throw Error('目标标签冲突，请检查并明确允许覆盖');
  const engine = (await new DockerResources(e).info()).ID;
  if (!engine) throw Error('引擎身份未知');
  return {
    source,
    dest,
    platform,
    ...m,
    previousLocal: local?.Id ?? null,
    previousRemote,
    engine,
    sourceAddress: from.address,
    targetAddress: address,
    push: !!to,
    replace,
  } satisfies SyncItem;
}
export async function syncItem(
  e: DockerEngine,
  p: SyncItem,
  from: Connection,
  to: Connection | undefined,
  signal: AbortSignal,
  saved?: string,
  beforeTag?: (ref: string) => Promise<void>,
) {
  if (
    from.address !== p.sourceAddress ||
    (to?.address ?? from.address) !== p.targetAddress ||
    (await new DockerResources(e).info()).ID !== p.engine
  )
    throw Error('连接已变化，请重新预检');
  const current = await resolveManifest(from, p.source, p.platform, signal);
  if (current?.index !== p.index || current.manifest !== p.manifest || current.config !== p.config)
    throw Error('源标签已变化，请重新预检');
  const ref = engineAddress(p.targetAddress) + '/' + p.dest.repository + ':' + p.dest.tag;
  const wanted = (i: Awaited<ReturnType<typeof inspectImage>>) =>
    !!i &&
    [p.manifest, p.config].includes(i.Id) &&
    supportsPlatform(p.platform, inspectedPlatform(i));
  const target = () => inspectImage(e, ref);
  const checkRemote = async () => {
    if (!to) return null;
    const r = await readRegistryManifest(
      to.address,
      p.dest.repository,
      p.dest.tag,
      to.login,
      signal,
    );
    return r === 'MISSING' ? null : r.digest;
  };
  let remote = await checkRemote();
  if (wanted(await target()) && (!to || remote === p.manifest || (saved && remote === saved)))
    return { digest: remote ?? p.manifest, skipped: true };
  if (
    to &&
    remote &&
    remote !== p.previousRemote &&
    remote !== p.manifest &&
    remote !== saved &&
    wanted(await target())
  ) {
    const observed = await resolveManifest(to, p.dest, p.platform, signal);
    if (observed?.index === remote && observed.manifest === remote && observed.config === p.config)
      return { digest: remote, skipped: true };
  }
  if (to && remote !== p.previousRemote && remote !== p.manifest && remote !== saved)
    throw Error('目标仓库标签已变化，请重新预检');
  const pinned = engineAddress(from.address) + '/' + p.source.repository + '@' + p.manifest;
  if (!wanted(await inspectImage(e, pinned)))
    await new DockerResources(e).pull(
      pinned,
      registryAuthHeader(engineAddress(from.address), from.login),
      p.platform,
    );
  const pulled = await inspectImage(e, pinned);
  if (!pulled || !wanted(pulled)) throw Error('拉取的镜像身份或平台不匹配');
  const prior = await target();
  if (!wanted(prior)) {
    if ((prior?.Id ?? null) !== p.previousLocal) throw Error('目标本地标签发生变化');
    await beforeTag?.(ref);
    if ((await target())?.Id !== prior?.Id) throw Error('打标前本地镜像状态发生变化');
    await tagImage(e, pulled.Id, ref);
  }
  if (!wanted(await target())) throw Error('本地标签校验失败');
  if (!to) return { digest: p.manifest, skipped: false };
  remote = await checkRemote();
  if (remote === p.manifest || (saved && remote === saved))
    return { digest: remote, skipped: true };
  if (remote !== p.previousRemote) throw Error('推送前远端标签发生变化');
  const digest = await pushImage(
    e,
    engineAddress(p.targetAddress) + '/' + p.dest.repository,
    p.dest.tag,
    registryAuthHeader(engineAddress(to.address), to.login),
  );
  const actual = await resolveManifest(to, p.dest, p.platform, signal);
  if (actual?.config !== p.config || actual.manifest !== digest)
    throw Error('推送后的清单校验失败');
  return { digest, skipped: false };
}
