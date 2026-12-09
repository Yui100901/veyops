import { DockerEngine, EngineError, readBytes } from './engine';
import { DockerResources } from './resources';
import { listContainers, type Container } from './containers';
import { hash, imageId, objectName } from './app-transfer/types';
type Volume = {
  Name: string;
  Driver: string;
  Scope: string;
  CreatedAt?: string;
  Labels?: Record<string, string>;
  Options?: object;
  UsageData?: { Size: number; RefCount: number };
};
type Image = {
  Id: string;
  ParentId?: string;
  RepoTags?: string[] | null;
  RepoDigests?: string[] | null;
  Labels?: Record<string, string>;
  Size: number;
  SharedSize?: number;
  Containers?: number;
  Created: number;
};
type Usage = { Volumes?: Volume[]; Images?: Image[] };
export interface FleetResource {
  kind: 'image' | 'volume';
  name: string;
  engine: string;
  identity: string;
  refs: string[];
  bytes: number | null;
  releasable: number | null;
  tags: string[];
  digests?: string[];
  observedAt: number;
}
const number = (n: unknown) =>
  typeof n === 'number' && Number.isSafeInteger(n) && n >= 0 ? n : null;
export async function fleetInventory(e: DockerEngine, imagesOnly = false) {
  const api = new DockerResources(e),
    before = await e.json<{ ID: string; SystemTime?: string }>('/info');
  if (!before.ID) throw Error('无法读取引擎身份');
  const [containers, images, volumes, usage] = await Promise.all([
    listContainers(e) as Promise<(Container & { ImageID: string })[]>,
    api.images<Image[]>(),
    imagesOnly ? { Volumes: [] } : api.volumes<{ Volumes: Volume[] | null }>(),
    imagesOnly
      ? ({} as Usage)
      : e.json<Usage>('/system/df?type=image&type=volume').catch(() => ({}) as Usage),
  ]);
  if (containers.length > 3000 || images.length > 2000 || (volumes.Volumes?.length ?? 0) > 2000)
    throw Error('清单超过单机读取预算，无法确认完整引用');
  const result: FleetResource[] = [],
    observedAt = Date.now();
  const imageUsers = new Map<string, string[]>(),
    volumeUsers = new Map<string, string[]>();
  const addUser = (users: Map<string, string[]>, key: string, name: string) => {
    const existing = users.get(key);
    if (existing) existing.push(name);
    else users.set(key, [name]);
  };
  let unknownImage = false,
    unknownMounts = false;
  for (const c of containers) {
    const label = (c.Names[0] || c.Id) + ' (' + c.State + ')';
    if (imageId.test(c.ImageID)) addUser(imageUsers, c.ImageID, label);
    else unknownImage = true;
    if (!Array.isArray(c.Mounts)) {
      unknownMounts = true;
      continue;
    }
    const names = new Set(
      c.Mounts.filter((m) => m.Type === 'volume' && m.Name).map((m) => m.Name!),
    );
    for (const name of names) addUser(volumeUsers, name, label);
  }
  const parents = new Set(images.map((i) => i.ParentId)),
    imageUsage = new Map(usage.Images?.map((i) => [i.Id, i])),
    volumeUsage = new Map(usage.Volumes?.map((v) => [v.Name, v.UsageData]));

  for (const img of images) {
    if (!imageId.test(img.Id)) throw Error('镜像身份不可读');
    const tags = (img.RepoTags ?? []).filter((t) => t !== '<none>:<none>').sort(),
      ds = (img.RepoDigests ?? []).slice().sort(),
      u = imageUsage.get(img.Id);
    const reasons = (imageUsers.get(img.Id) ?? []).slice();
    if (unknownImage) reasons.push('部分容器镜像身份未知');
    if (parents.has(img.Id)) reasons.push('其他镜像依赖此父镜像');
    if ((u?.Containers ?? 0) > 0 && !reasons.length) reasons.push('引擎报告容器引用');
    if (ds.length > 1) reasons.push('多个仓库摘要共享镜像');
    if (tags.length > 1) reasons.push('多个标签共享镜像');
    if (
      Object.keys(img.Labels ?? {}).some(
        (l) => l.startsWith('io.veyops.') || l === 'com.docker.swarm.service.id',
      )
    )
      reasons.push('管理标签保护');
    const shared = number(u?.SharedSize),
      bytes = number(img.Size);
    result.push({
      kind: 'image',
      name: img.Id,
      engine: before.ID,
      identity: hash([before.ID, img.Id, tags, ds, img.Created]),
      refs: reasons,
      tags,
      digests: ds,
      bytes,
      releasable:
        shared === null || bytes === null || reasons.length ? null : Math.max(0, bytes - shared),
      observedAt,
    });
  }
  for (const v of volumes.Volumes ?? []) {
    if (!objectName.test(v.Name)) continue;
    const reasons = (volumeUsers.get(v.Name) ?? []).slice();
    if (unknownMounts) reasons.push('部分容器挂载未知');
    if ((volumeUsage.get(v.Name)?.RefCount ?? 0) > 0 && !reasons.length)
      reasons.push('引擎报告卷仍有引用');
    const age = Date.parse(before.SystemTime ?? '') - Date.parse(v.CreatedAt ?? '');
    if (
      !Number.isFinite(age) ||
      age < 3000 ||
      v.Driver !== 'local' ||
      v.Scope !== 'local' ||
      Object.keys(v.Options ?? {}).length
    )
      reasons.push('卷身份、年龄或驱动不能确认');
    if (Object.keys(v.Labels ?? {}).length) reasons.push('卷标签或所有者保护');
    const bytes = number(volumeUsage.get(v.Name)?.Size);
    result.push({
      kind: 'volume',
      name: v.Name,
      engine: before.ID,
      identity: hash([before.ID, v.Name, v.CreatedAt, v.Driver, v.Scope, v.Options, v.Labels]),
      refs: reasons,
      bytes,
      releasable: reasons.length ? null : bytes,
      tags: [],
      observedAt,
    });
  }
  if ((await api.info()).ID !== before.ID) throw Error('读取期间引擎身份已变化');
  return result;
}
export async function reclaim(
  e: DockerEngine,
  p: FleetResource,
  current: FleetResource | undefined,
) {
  if (
    !current ||
    current.engine !== p.engine ||
    current.identity !== p.identity ||
    current.refs.length
  )
    return { status: 'SKIPPED', message: current?.refs.join('、') || '资源缺失或身份变化' };
  const image = p.kind === 'image';
  if (image ? !imageId.test(p.name) : !objectName.test(p.name)) throw Error('资源名称无效');
  const path = (image ? '/images/' : '/volumes/') + encodeURIComponent(p.name),
    exists = () => e.json(image ? path + '/json' : path);
  try {
    const response = await readBytes(
      await e.stream(path + (image ? '?force=0&noprune=1' : '?force=0'), 'DELETE'),
    );
    return {
      status: 'DONE',
      message: image
        ? '引擎返回 ' + JSON.parse(response.toString()).length + ' 条删除记录，实际回收字节未知'
        : '引擎确认删除，实际回收字节未知',
    };
  } catch (error) {
    if (error instanceof EngineError && error.status === 409)
      return { status: 'SKIPPED', message: '引擎报告仍被引用' };
    if (error instanceof EngineError && error.status === 404)
      return { status: 'SKIPPED', message: '资源已不存在' };
    try {
      await exists();
      return { status: 'FAILED', message: '删除未获确认，复查资源仍存在' };
    } catch (check) {
      if (check instanceof EngineError && check.status === 404)
        return { status: 'ABSENT', message: '复查资源已不存在，删除应答未确认' };
      return { status: 'UNKNOWN', message: '连接中断，资源状态未知' };
    }
  }
}

export async function checkReclamation(e: DockerEngine, p: FleetResource) {
  if ((await new DockerResources(e).info()).ID !== p.engine)
    return { status: 'UNKNOWN', message: '引擎身份发生变化，无法复查' };
  try {
    if (p.kind === 'image') await new DockerResources(e).image(p.name);
    else await new DockerResources(e).volume(p.name);
    return { status: 'FAILED', message: '连接恢复，目标仍存在；需重新预检' };
  } catch (err) {
    return err instanceof EngineError && err.status === 404
      ? { status: 'ABSENT', message: '连接恢复后确认已不存在，删除应答未知' }
      : { status: 'UNKNOWN', message: '本项状态仍未确认' };
  }
}
