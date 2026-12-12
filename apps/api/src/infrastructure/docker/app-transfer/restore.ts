import { isIP } from 'node:net';
import { createReadStream } from 'node:fs';
import { join } from 'node:path';
import { goVolumeCopy } from './go-volume';
import { Readable } from 'node:stream';
import { setTimeout as delay } from 'node:timers/promises';
import { DockerEngine, readBytes, EngineError } from '../engine';
import { DockerResources } from '../resources';
import { listContainers, type Container } from '../containers';
import { enginePlatform, inspectImage, inspectedPlatform, supportsPlatform } from '../images';
import { loadWithoutTags } from '../restore-image';
import {
  check,
  hash,
  objectName,
  safeBind,
  transferOwner,
  failureStatus,
  type Action,
  type AppContainer,
  type Manifest,
  type Journal,
  type RestoreInput,
} from './types';
import { getVolume, putVolume, treeReceipt, volumeAccess } from './volume';
interface Volume {
  Name: string;
  Driver: string;
  Scope: string;
  CreatedAt?: string;
  Options?: object;
  Labels?: Record<string, string>;
}
interface Network {
  Id: string;
  Name: string;
  Driver: string;
  Internal: boolean;
  Scope: string;
  Options?: object;
  Labels?: Record<string, string>;
}
const volumeIdentity = (v: Volume) =>
  hash([v.Name, v.Driver, v.Scope, v.CreatedAt, v.Options, v.Labels]);
const lookup = (map: Record<string, string>, key: string) =>
  Object.hasOwn(map, key) ? map[key] : undefined;
const networkName = (input: RestoreInput, source: string) =>
  lookup(input.networkMap ?? {}, source) ?? source;
const volumeName = (owner: string, i: number) => 'veyops-move-' + owner + '-' + i;
const containerName = (prefix: string, name: string) => (prefix ? prefix + '-' + name : name);
function bindChoices(containers: Container[]) {
  const paths = new Map<string, boolean>();
  for (const c of containers)
    for (const m of c.Mounts ?? [])
      if (m.Type === 'bind' && m.Source && safeBind(m.Source))
        paths.set(m.Source, !!m.RW || !!paths.get(m.Source));
  return paths;
}
function overlaps(a: string, b: string) {
  return ['', '0.0.0.0', '::'].includes(a) || ['', '0.0.0.0', '::'].includes(b) || a === b;
}
function portBindingKey(c: AppContainer, p: AppContainer['ports'][number]) {
  return [c.name, p.port, p.ip, p.host].join('/');
}
function mappedPorts(c: AppContainer, input: RestoreInput) {
  return c.ports.map((p) => {
    const target = input.portMap?.[portBindingKey(c, p)];
    return target ? { port: p.port, ip: target.ip, host: target.host } : p;
  });
}
async function publishedPorts(api: DockerResources, containers: Container[]) {
  const ports: { host: string; ip: string; protocol: string; name: string }[] = [];
  for (const c of containers) {
    if (['exited', 'created', 'dead'].includes(c.State)) {
      const live = await api.container<{
        HostConfig: { PortBindings?: Record<string, { HostIp: string; HostPort: string }[]> };
      }>(c.Id);
      for (const [key, bindings] of Object.entries(live.HostConfig.PortBindings ?? {}))
        for (const b of bindings ?? [])
          if (b.HostPort && b.HostPort !== '0')
            ports.push({
              host: b.HostPort,
              ip: b.HostIp || '',
              protocol: key.split('/')[1],
              name: c.Names?.[0] || c.Id,
            });
    }
    for (const p of c.Ports ?? [])
      if (p.PublicPort)
        ports.push({
          host: String(p.PublicPort),
          ip: p.IP || '',
          protocol: p.Type,
          name: c.Names?.[0] || c.Id,
        });
  }
  return ports;
}
export async function restorePlan(
  e: DockerEngine,
  m: Manifest,
  input: RestoreInput,
  owner: string,
) {
  const api = new DockerResources(e),
    engine = (await api.info()).ID,
    platform = await enginePlatform(e),
    containers = await listContainers(e),
    networks = await api.networks<Network[]>(),
    volumes = (await api.volumes<{ Volumes: Volume[] | null }>()).Volumes ?? [];
  check(engine && engine !== m.engine, '请选择与源引擎不同的目标');
  if (m.engine.startsWith('dm-v1:'))
    check(
      !containers.some((live) => m.containers.some((source) => source.id === live.Id)),
      '目标仍包含 dm 包中的源容器，请选择独立目标',
    );
  const binds = bindChoices(containers),
    blocks: string[] = [],
    warnings: string[] = ['容器可写层和 bind 文件由外部提供。网络地址由目标引擎分配。'],
    actions: Action[] = [],
    facts: unknown[] = [engine, platform, m, input, owner];
  const networkSnapshot: Record<string, string> = Object.create(null),
    volumeSnapshot: Record<string, string> = Object.create(null);
  const authorizedBindings = new Set(
    m.containers.flatMap((c) => c.ports.map((p) => portBindingKey(c, p))),
  );
  for (const [key, target] of Object.entries(input.portMap ?? {})) {
    check(
      authorizedBindings.has(key) &&
        target &&
        typeof target === 'object' &&
        Object.keys(target).length === 2 &&
        typeof target.ip === 'string' &&
        (target.ip === '' || !!isIP(target.ip)) &&
        typeof target.host === 'string' &&
        /^[1-9]\d{0,4}$/.test(target.host) &&
        Number(target.host) <= 65535,
      '端口映射无效或不属于此包',
    );
  }
  const ports = authorizedBindings.size ? await publishedPorts(api, containers) : [];
  for (const i of m.images) {
    const existing = await inspectImage(e, i.id);
    if (!supportsPlatform(platform, i.platform))
      blocks.push('平台不匹配：' + i.platform + ' → ' + platform);
    if (!existing && !i.archive)
      blocks.push('缺少镜像 ' + i.id + '，请在目标端准备该 ID 或重新生成离线包');
    facts.push([i.id, existing?.Id]);
    actions.push({ kind: 'image', name: i.id, action: existing ? '复用固定 ID' : '导入离线镜像' });
  }
  const destinations = new Set<string>();
  for (const source of Object.keys(input.networkMap ?? {})) {
    if (!m.networks.some((n) => n.name === source)) blocks.push('清单中没有源网络：' + source);
  }
  for (const n of m.networks) {
    const dest = networkName(input, n.name);
    if (
      !objectName.test(dest) ||
      (dest !== n.name &&
        [n.name, dest].some((name) => ['bridge', 'host', 'none', 'default'].includes(name)))
    )
      blocks.push('内置网络或无效名称无法映射：' + n.name + ' → ' + dest);
    if (destinations.has(dest)) blocks.push('多个源网络指向同一目标网络：' + dest);
    destinations.add(dest);
    const matches = networks.filter((i) => i.Name === dest);
    if (matches.length > 1) blocks.push('目标网络名称不唯一：' + dest);
    const present = matches[0];
    if (present) networkSnapshot[dest] = present.Id;
    facts.push([dest, present?.Id, present?.Driver, present?.Internal, present?.Options]);
    if (
      present &&
      (present.Driver !== n.driver ||
        present.Internal !== n.internal ||
        present.Scope !== 'local' ||
        (!['bridge', 'none'].includes(n.name) && Object.keys(present.Options ?? {}).length))
    )
      blocks.push('目标网络不兼容：' + dest);
    if (!present && ['bridge', 'none'].includes(n.name)) blocks.push('缺少默认网络 ' + n.name);
    actions.push({
      kind: 'network',
      name: n.name,
      action: (present ? '复用网络 ' : '创建独立 bridge 网络 ') + dest,
    });
  }
  for (const [i, v] of m.volumes.entries()) {
    const mapping = lookup(input.volumeMap, v.name),
      dest = mapping || volumeName(owner, i),
      present = volumes.find((x) => x.Name === dest);
    if (present) volumeSnapshot[dest] = volumeIdentity(present);
    facts.push([dest, present?.Driver, present?.CreatedAt, present?.Options, present?.Labels]);
    if (v.archive && mapping) blocks.push('已复制的数据只能恢复到独立新卷：' + v.name);
    if (mapping && (!present || present.Driver !== v.driver))
      blocks.push('外部卷映射缺失或驱动不同：' + v.name);
    if (!mapping && present) blocks.push('预定的新卷已被占用：' + dest);
    if (!mapping && !v.archive && (!input.empty || v.driver !== 'local' || !v.copyable))
      blocks.push(v.name + ' 缺少业务数据，请明确映射已有卷或为支持的本地命名卷选择仅恢复配置');
    if (!mapping && volumes.some((x) => x.Name === v.name))
      warnings.push('目标已有同名卷 ' + v.name + '，另建 ' + dest);
    actions.push({
      kind: 'volume',
      name: v.name,
      action:
        (mapping ? '使用外部数据 ' : v.archive ? '复制并核验到 ' : '仅配置，创建空卷 ') + dest,
    });
  }
  for (const c of m.containers) {
    const name = containerName(input.prefix, c.name);
    check(objectName.test(name), '目标容器名称过长或无效');
    if (containers.some((x) => x.Names?.includes('/' + name))) blocks.push('容器名称冲突：' + name);
    for (const p of mappedPorts(c, input)) {
      const protocol = p.port.split('/')[1];
      const conflict = ports.find(
        (port) => port.host === p.host && port.protocol === protocol && overlaps(p.ip, port.ip),
      );
      if (conflict) blocks.push('端口冲突：' + p.host + '/' + protocol + ' · ' + conflict.name);
      ports.push({ host: p.host, protocol, ip: p.ip, name });
      actions.push({
        kind: 'port',
        name: name + ' · ' + p.port,
        action: (p.ip || '*') + ':' + p.host,
      });
    }
    for (const mount of c.mounts)
      if (mount.kind === 'bind') {
        const mapped = lookup(input.bindMap, mount.source);
        if (!mapped || !binds.has(mapped) || (mount.rw && !binds.get(mapped)))
          blocks.push('请将 bind ' + mount.source + ' 映射到目标已授权且权限匹配的路径');
        facts.push([mount.source, mapped, mapped && binds.get(mapped)]);
      }
    actions.push({
      kind: 'container',
      name,
      action: input.start && c.running ? '创建，启动并核验健康' : '创建并保持停止',
    });
  }
  return {
    networkSnapshot,
    volumeSnapshot,
    fingerprint: hash([...facts, blocks]),
    actions,
    blocks,
    warnings,
    bindOptions: [...binds.keys()].sort(),
    volumeOptions: volumes.map((v) => v.Name).sort(),
    platform,
    engine,
  };
}
async function write(e: DockerEngine, path: string, body: object) {
  return readBytes(
    await e.stream(path, 'POST', Readable.from([JSON.stringify(body)]), {
      'Content-Type': 'application/json',
    }),
  );
}
function body(
  c: AppContainer,
  m: Manifest,
  input: RestoreInput,
  owner: string,
  networkIds: Map<string, string>,
) {
  const bindings: Record<string, { HostIp: string; HostPort: string }[]> = {};
  for (const p of mappedPorts(c, input))
    (bindings[p.port] ??= []).push({ HostIp: p.ip, HostPort: p.host });
  const mounts = c.mounts.map((v) =>
    v.kind === 'tmpfs'
      ? { Type: 'tmpfs', Target: v.target, ReadOnly: !v.rw }
      : v.kind === 'bind'
        ? {
            Type: 'bind',
            Source: lookup(input.bindMap, v.source),
            Target: v.target,
            ReadOnly: !v.rw,
          }
        : {
            Type: 'volume',
            Source:
              lookup(input.volumeMap, v.source) ||
              volumeName(
                owner,
                m.volumes.findIndex((x) => x.name === v.source),
              ),
            Target: v.target,
            ReadOnly: !v.rw,
            VolumeOptions: { NoCopy: true },
          },
  );
  return {
    ...c.config,
    Image: c.image,
    Labels: { ...(c.config.Labels as object), [transferOwner]: owner },
    HostConfig: {
      NetworkMode: networkName(input, c.networks[0].name),
      RestartPolicy: { Name: c.restart.Name, MaximumRetryCount: c.restart.MaximumRetryCount },
      ReadonlyRootfs: c.readonlyRoot,
      PortBindings: bindings,
      Mounts: mounts,
    },
    NetworkingConfig: {
      EndpointsConfig: Object.fromEntries(
        c.networks.map((n) => [
          networkName(input, n.name),
          {
            NetworkID: networkIds.get(n.name),
            ...(!['bridge', 'none'].includes(n.name) && { Aliases: n.aliases }),
          },
        ]),
      ),
    },
  };
}
export async function restoreApp(
  e: DockerEngine,
  m: Manifest,
  input: RestoreInput,
  owner: string,
  dir: string,
  expected: string,
  log: Journal,
) {
  const plan = await restorePlan(e, m, input, owner);
  check(
    !plan.blocks.length && plan.fingerprint === expected,
    '目标状态已变化，请重新预检。' + plan.blocks.join('；'),
  );
  const api = new DockerResources(e),
    networkIds = new Map<string, string>(),
    created: { id: string; name: string; start: boolean }[] = [];
  for (const img of m.images) {
    if (!(await inspectImage(e, img.id))) {
      check(img.archive, '缺少离线镜像');
      try {
        await loadWithoutTags(e, createReadStream(join(dir, img.archive.file)));
      } catch (err) {
        if (failureStatus(err) !== 'UNKNOWN' || !(await inspectImage(e, img.id))) throw err;
      }
    }
    const verified = await inspectImage(e, img.id);
    check(
      verified?.Id === img.id && inspectedPlatform(verified) === img.platform,
      '镜像恢复校验失败',
    );
    await log('image', img.id, 'VERIFIED');
  }
  for (const n of m.networks) {
    const dest = networkName(input, n.name);
    const matches = (await api.networks<Network[]>()).filter((x) => x.Name === dest);
    let live = matches[0];
    check(
      matches.length <= 1 && live?.Id === lookup(plan.networkSnapshot, dest),
      '预检网络已变化：' + dest,
    );
    if (!live) {
      const res = JSON.parse(
        (
          await write(e, '/networks/create', {
            Name: dest,
            Driver: 'bridge',
            Internal: n.internal,
            CheckDuplicate: true,
            Labels: { [transferOwner]: owner },
          })
        ).toString(),
      );
      live = await api.network<Network>(res.Id);
      check(live.Labels?.[transferOwner] === owner, '目标网络归属已变化');
    }
    check(
      live.Name === dest && live.Driver === n.driver && live.Internal === n.internal,
      '目标网络配置不匹配',
    );
    networkIds.set(n.name, live.Id);
    await log('network', n.name, 'READY', dest + ' · ' + live.Id);
  }
  for (const [i, v] of m.volumes.entries()) {
    const mapped = lookup(input.volumeMap, v.name);
    if (mapped) {
      const reused = await api.volume<Volume>(mapped);
      check(volumeIdentity(reused) === lookup(plan.volumeSnapshot, mapped), '外部卷已变化');
      await log('volume', v.name, 'EXTERNAL', mapped);
      continue;
    }
    const name = volumeName(owner, i);
    const live = JSON.parse(
      (
        await write(e, '/volumes/create', {
          Name: name,
          Driver: 'local',
          Labels: { [transferOwner]: owner },
        })
      ).toString(),
    ) as Volume;
    check(
      live.Name === name &&
        live.Driver === 'local' &&
        live.Labels?.[transferOwner] === owner &&
        !Object.keys(live.Options ?? {}).length,
      '候选卷归属或驱动不匹配',
    );
    plan.volumeSnapshot[name] = volumeIdentity(live);
    if (!v.archive) {
      await log('volume', v.name, 'CONFIG_ONLY', name);
      continue;
    }
    await log('volume', v.name, 'COPYING', name);
    try {
      await volumeAccess(e, name, m.images[0].id, true, 'helper-' + owner, async (id, path) => {
        check(
          !(await listContainers(e)).some(
            (c) => c.Id !== id && c.Mounts?.some((m) => m.Name === name),
          ),
          '候选卷已被其他容器引用',
        );
        // Docker pins a volume while the helper holds its mount. Verify the pinned instance before uploading any bytes.
        check(
          volumeIdentity(await api.volume<Volume>(name)) === plan.volumeSnapshot[name],
          '恢复写入前目标卷已变化',
        );
        const empty = await treeReceipt(await getVolume(e, id, path), e.signal);
        check(!empty.files && !empty.directories, '目标卷非空，已停止写入');
        try {
          const archive = v.archive!;
          const file = join(dir, archive.file);
          const binary = process.env.VEYOPS_APP_TRANSFER_GO_BINARY;
          if (binary)
            await goVolumeCopy(binary, e, {
              operation: 'restore',
              engineID: plan.engine,
              owner,
              volume: name,
              helper: id,
              path,
              file,
              limit: archive.bytes,
              sha256: archive.sha256,
            });
          else await putVolume(e, id, path, file);
        } catch (err) {
          if (failureStatus(err) !== 'UNKNOWN') throw err;
          // Docker may have written the entire upload before losing the response.
          // Check the complete tree through the same pinned mount before accepting it.
          const observed = await treeReceipt(await getVolume(e, id, path), e.signal);
          if (hash(observed) !== hash(v.tree)) throw err;
          return;
        }
        const tree = await treeReceipt(await getVolume(e, id, path), e.signal);
        check(hash(tree) === hash(v.tree), '目标卷的文件内容、目录、属主或权限校验失败');
      });
    } catch (error) {
      await log('volume', v.name, failureStatus(error), name);
      throw error;
    }
    await log(
      'volume',
      v.name,
      v.tree!.files || v.tree!.directories > 0 ? 'VERIFIED' : 'EMPTY',
      name + ' · ' + v.tree!.files + ' 文件 · ' + v.tree!.bytes + ' 字节 · ' + v.tree!.digest,
    );
  }
  for (const [name, identity] of Object.entries(plan.volumeSnapshot))
    check(volumeIdentity(await api.volume<Volume>(name)) === identity, '目标卷身份已变化：' + name);
  const binds = bindChoices(await listContainers(e));
  for (const c of m.containers) {
    for (const v of c.mounts.filter((v) => v.kind === 'bind')) {
      const path = lookup(input.bindMap, v.source);
      check(path && binds.has(path) && (!v.rw || binds.get(path)), '目标 bind 已变化');
    }
    const name = containerName(input.prefix, c.name);
    if (c.ports.length) {
      const live = await publishedPorts(api, await listContainers(e));
      for (const p of mappedPorts(c, input))
        check(
          !live.some(
            (binding) =>
              binding.host === p.host &&
              binding.protocol === p.port.split('/')[1] &&
              overlaps(binding.ip, p.ip),
          ),
          '容器创建前目标端口已被占用：' + p.host,
        );
    }
    const currentNetworks = await api.networks<Network[]>();
    for (const n of c.networks) {
      const dest = networkName(input, n.name);
      const matches = currentNetworks.filter((x) => x.Name === dest);
      check(
        matches.length === 1 && matches[0].Id === networkIds.get(n.name),
        '容器创建前目标网络已变化：' + dest,
      );
    }
    const id = await api.create(name, body(c, m, input, owner, networkIds));
    created.push({ id, name, start: input.start && c.running });
    await log('container', name, 'CREATED', id);
  }
  for (const c of created.filter((x) => x.start)) await api.control(c.id, 'START');
  for (const c of created.filter((x) => x.start)) {
    const end = Date.now() + 60000;
    for (;;) {
      e.signal.throwIfAborted();
      const live = await api.container(c.id);
      check(
        live.Config.Labels?.[transferOwner] === owner && live.State.Status === 'running',
        '候选容器未在运行：' + c.name,
      );
      if (!live.State.Health || live.State.Health.Status === 'healthy') break;
      check(
        live.State.Health.Status !== 'unhealthy' && Date.now() < end,
        '候选容器健康检查失败：' + c.name,
      );
      await delay(500, undefined, { signal: e.signal });
    }
    await log('container', c.name, 'RUNNING', c.id);
  }
}
// A lost reply can leave helpers and partially written volumes on the daemon.
export async function requireCleanRestore(e: DockerEngine, owner: string) {
  const api = new DockerResources(e);
  const containers = await listContainers(e);
  const volumes = await api.volumes<{ Volumes: Volume[] | null; Warnings?: string[] }>();
  const networks = await api.networks<Network[]>();
  check(!volumes.Warnings?.length, '目标卷清单不完整，无法重试');
  const remaining = [...containers, ...(volumes.Volumes ?? []), ...networks].some((item) =>
    [owner, 'helper-' + owner].includes(item.Labels?.[transferOwner] ?? ''),
  );
  check(!remaining, '原任务仍有候选资源，请先清理并重新核对');
}
// Label discovery also finds objects created before a disconnected HTTP response or worker interruption.
export async function cleanupOwned(e: DockerEngine, owner: string, log: Journal) {
  const api = new DockerResources(e),
    failures: string[] = [];
  async function clean(kind: string, name: string, fn: () => Promise<void>) {
    try {
      await fn();
      await log(kind, name, 'CLEANED');
    } catch (err) {
      if (err instanceof EngineError && err.status === 404) return;
      failures.push(name);
      await log(kind, name, 'UNKNOWN');
    }
  }
  for (const c of await listContainers(e)) {
    const o = c.Labels?.[transferOwner];
    if (o !== owner && o !== 'helper-' + owner) continue;
    await clean('container', c.Id, async () => {
      const live = await api.container(c.Id);
      check(live.Config.Labels?.[transferOwner] === o, '容器身份变化');
      if (live.State.Status === 'running') await api.control(c.Id, 'STOP');
      await readBytes(
        await e.stream(
          '/containers/' + c.Id + '?force=0&v=' + (o === 'helper-' + owner ? '1' : '0'),
          'DELETE',
        ),
      );
    });
  }
  for (const v of (await api.volumes<{ Volumes: Volume[] | null }>()).Volumes ?? [])
    if (v.Labels?.[transferOwner] === owner)
      await clean('volume', v.Name, async () => {
        const live = await api.volume<Volume>(v.Name);
        check(
          live.CreatedAt === v.CreatedAt && live.Labels?.[transferOwner] === owner,
          '卷身份变化',
        );
        await readBytes(
          await e.stream('/volumes/' + encodeURIComponent(v.Name) + '?force=0', 'DELETE'),
        );
      });
  for (const n of await api.networks<Network[]>())
    if (n.Labels?.[transferOwner] === owner)
      await clean('network', n.Name, async () => {
        const live = await api.network<Network>(n.Id);
        check(live.Id === n.Id && live.Labels?.[transferOwner] === owner, '网络身份变化');
        await readBytes(await e.stream('/networks/' + encodeURIComponent(n.Id), 'DELETE'));
      });
  check(!failures.length, '需要人工核查本次候选资源：' + failures.join('、'));
}
