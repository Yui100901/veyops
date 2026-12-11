import { DockerResources } from '../resources';
import { type Container, listContainers } from '../containers';
import { DockerEngine } from '../engine';
import { inspectImage, inspectedPlatform } from '../images';
import type { RecreationInspect } from '../recreation-plan';
import {
  check,
  hash,
  imageId,
  objectName,
  safePath,
  transferOwner,
  type AppContainer,
  type AppVolume,
  type Manifest,
  type CaptureInput,
} from './types';
const configFields = [
  'Env',
  'Cmd',
  'Entrypoint',
  'WorkingDir',
  'User',
  'Labels',
  'ExposedPorts',
  'Healthcheck',
  'StopSignal',
  'StopTimeout',
  'Tty',
  'OpenStdin',
  'Domainname',
  'Hostname',
];
export const portKey = /^(?:[1-9]\d{0,4})\/(?:tcp|udp|sctp)$/;
export const portableConfig = (config: Record<string, unknown>) =>
  Object.fromEntries(configFields.filter((k) => config[k] != null).map((k) => [k, config[k]]));
const ownLabel = (k: string) => k.startsWith('io.veyops.') || k.startsWith('com.docker.');
export function safeLabels(labels: Record<string, string>) {
  return Object.fromEntries(Object.entries(labels).filter(([k]) => !ownLabel(k)));
}
export function volumeUse(containers: Container[], name: string) {
  return containers
    .filter((c) => c.Mounts?.some((m) => m.Type === 'volume' && m.Name === name && m.RW))
    .map((c) => ({ id: c.Id, name: c.Names?.[0]?.replace(/^\//, '') || c.Id, state: c.State }))
    .sort((a, b) => a.id.localeCompare(b.id));
}
export function project(c: RecreationInspect): AppContainer {
  const name = c.Name.replace(/^\//, ''),
    h = c.HostConfig,
    config = portableConfig(c.Config),
    labels = c.Config.Labels ?? {};
  check(
    objectName.test(name) &&
      imageId.test(c.Image) &&
      ['running', 'exited', 'created'].includes(c.State.Status),
    '仅支持身份明确的独立或 Compose 容器',
  );
  check(
    !labels['com.docker.swarm.service.id'] && !labels[transferOwner]?.startsWith('helper-'),
    'Swarm 和临时容器不可作为迁移来源',
  );
  check(
    !h.Privileged &&
      !h.AutoRemove &&
      !h.PublishAllPorts &&
      !h.ContainerIDFile &&
      !c.Config.MacAddress,
    '存在特权、动态端口、固定 MAC 或自动删除设置',
  );
  const nonempty = (v: unknown) =>
    Array.isArray(v) ? v.length : v && typeof v === 'object' ? Object.keys(v).length : Boolean(v);
  for (const key of [
    'Devices',
    'DeviceRequests',
    'CapAdd',
    'CapDrop',
    'SecurityOpt',
    'Links',
    'VolumesFrom',
    'ExtraHosts',
    'Sysctls',
    'GroupAdd',
    'DeviceCgroupRules',
    'Dns',
    'DnsOptions',
    'DnsSearch',
    'Ulimits',
    'StorageOpt',
    'Memory',
    'NanoCpus',
    'CpuQuota',
    'CpusetCpus',
    'MemoryReservation',
    'MemorySwap',
    'MemorySwappiness',
    'CpuPeriod',
    'CpuShares',
    'CpusetMems',
    'OomKillDisable',
    'OomScoreAdj',
    'PidsLimit',
    'BlkioWeight',
    'DeviceReadBps',
    'DeviceWriteBps',
    'DeviceReadIOps',
    'DeviceWriteIOps',
    'CgroupParent',
    'Init',
    'PortSpecs',
  ])
    check(!nonempty(h[key]), '请先单独映射容器设置 ' + key);
  check(
    !h.PidMode &&
      (!h.IpcMode || h.IpcMode === 'private') &&
      (!h.CgroupnsMode || ['host', 'private'].includes(String(h.CgroupnsMode))) &&
      !h.UTSMode &&
      !h.UsernsMode &&
      (!h.Runtime || h.Runtime === 'runc'),
    '宿主命名空间或自定义运行时需要专用迁移',
  );
  check(
    !Object.keys((h.LogConfig as { Config?: object })?.Config ?? {}).length,
    '容器日志驱动参数需要单独迁移',
  );
  check(
    h.ShmSize == null || Number(h.ShmSize) === 67108864 || Number(h.ShmSize) === 0,
    '自定义共享内存大小需要单独迁移',
  );
  const netMode = h.NetworkMode || 'bridge';
  check(!['host'].includes(netMode) && !netMode.includes(':'), '不支持该网络模式');
  const networks = Object.entries(c.NetworkSettings.Networks ?? {}).map(([n, ep]) => {
    check(
      objectName.test(n) &&
        n !== 'host' &&
        !ep.Links?.length &&
        !Object.values(ep.IPAMConfig ?? {}).some(Boolean) &&
        !Object.keys(ep.DriverOpts ?? {}).length,
      '固定地址或自定义网络端点需要单独迁移',
    );
    return {
      name: n,
      aliases: (ep.Aliases ?? []).filter((a) => a !== c.Id && a !== c.Id.slice(0, 12)),
    };
  });
  networks.sort((a, b) => Number(b.name === netMode) - Number(a.name === netMode));
  check(networks.length > 0, '源容器缺少可恢复的网络');
  const mounts = c.Mounts.map((m) => {
    check(
      safePath(m.Destination) && ['volume', 'bind', 'tmpfs'].includes(m.Type),
      '不支持的挂载目标或类型',
    );
    const spec = h.Mounts?.find((s) => s.Target === m.Destination);
    check(
      !spec?.VolumeOptions || Object.keys(spec.VolumeOptions).every((k) => k === 'NoCopy'),
      '卷子目录或其他卷选项需要单独处理',
    );
    const opts = spec as Record<string, unknown> | undefined;
    check(!opts?.BindOptions && !opts?.TmpfsOptions && !opts?.Consistency, '挂载选项需要专用迁移');
    const mount = m as typeof m & { Propagation?: string; Mode?: string };
    check(
      (!mount.Propagation || mount.Propagation === 'rprivate') &&
        (!mount.Mode ||
          mount.Mode.split(',').every(
            (o) => ['ro', 'rw', 'rprivate'].includes(o) || (m.Type === 'volume' && o === 'z'),
          )),
      '挂载传播或标签选项需要单独映射',
    );
    const named =
      m.Name &&
      (h.Binds?.some(
        (b) =>
          b.startsWith(m.Name + ':' + m.Destination) &&
          ['', ':'].includes(b.slice((m.Name + ':' + m.Destination).length)[0] || ''),
      ) ||
        spec?.Source === m.Name);
    const kind =
      m.Type === 'volume' ? (named ? 'named' : 'anonymous') : m.Type === 'tmpfs' ? 'tmpfs' : 'bind';
    const source = m.Type === 'volume' ? m.Name : m.Type === 'bind' ? m.Source : '';
    check(
      source !== undefined && (m.Type !== 'volume' || objectName.test(source)),
      '无法确认卷名称',
    );
    return { kind, source, target: m.Destination, rw: m.RW !== false } as const;
  });
  for (const [path, flags] of Object.entries((h.Tmpfs ?? {}) as Record<string, string>)) {
    check(safePath(path), 'tmpfs 目标路径无效');
    check(!flags, 'tmpfs 自定义选项需要单独处理');
    if (!mounts.some((m) => m.target === path))
      mounts.push({ kind: 'tmpfs', target: path, source: '', rw: true });
  }
  check(
    Object.keys(c.Config.Volumes ?? {}).every((p) => mounts.some((m) => m.target === p)),
    '镜像声明的卷缺少实际挂载',
  );
  const ports = Object.entries(h.PortBindings ?? {}).flatMap(([port, bindings]) =>
    (bindings ?? []).map((b) => {
      check(
        portKey.test(port) &&
          Number(port.split('/')[0]) <= 65535 &&
          /^\d+$/.test(b.HostPort) &&
          Number(b.HostPort) > 0 &&
          Number(b.HostPort) <= 65535,
        '仅支持固定发布端口',
      );
      return { port, ip: b.HostIp || '', host: b.HostPort };
    }),
  );
  config.Labels = safeLabels(labels);
  if (config.Hostname === c.Id.slice(0, 12)) delete config.Hostname;
  return {
    id: c.Id,
    name,
    image: c.Image,
    running: c.State.Running,
    config,
    ports,
    mounts,
    networks,
    restart: h.RestartPolicy ?? { Name: 'no', MaximumRetryCount: 0 },
    readonlyRoot: Boolean(h.ReadonlyRootfs),
  };
}
export async function capturePlan(e: DockerEngine, input: CaptureInput, estimate = false) {
  const api = new DockerResources(e),
    engine = (await api.info()).ID;
  check(engine, '无法读取源引擎身份');
  const identities: unknown[] = [];
  const all = await listContainers(e);
  const containers: AppContainer[] = [],
    volumes: AppVolume[] = [],
    images: Manifest['images'] = [],
    networks: Manifest['networks'] = [];
  for (const id of input.ids) {
    const raw = await api.container<RecreationInspect>(id);
    check(raw.Id === id, '源容器身份已变化');
    identities.push([id, raw.State.StartedAt, raw.State.FinishedAt, raw.RestartCount]);
    containers.push(project(raw));
  }
  const requested = new Set(input.volumes),
    blocks: string[] = [];
  for (const c of containers) {
    if (!images.some((i) => i.id === c.image)) {
      const i = await inspectImage(e, c.image);
      check(i && i.Id === c.image && i.Os === 'linux', '原始镜像丢失或不是 Linux 平台');
      images.push({ id: c.image, platform: inspectedPlatform(i) });
    }
    for (const { name } of c.networks)
      if (!networks.some((n) => n.name === name)) {
        const net = await api.network<{
          Id: string;
          Name: string;
          Driver: string;
          Internal: boolean;
          Options?: Record<string, string>;
        }>(name);
        check(
          net.Name === name &&
            ((name === 'none' && net.Driver === 'null') || net.Driver === 'bridge'),
          '仅支持本地 bridge 或 none 网络',
        );
        check(
          ['bridge', 'none'].includes(name) || !Object.keys(net.Options ?? {}).length,
          '自定义网络驱动参数需要单独映射',
        );
        identities.push(net.Id);
        networks.push({ name, driver: net.Driver, internal: !!net.Internal });
      }
    for (const m of c.mounts.filter((m) => m.kind === 'named' || m.kind === 'anonymous'))
      if (!volumes.some((v) => v.name === m.source)) {
        const v = await api.volume<{
          Name: string;
          Driver: string;
          Scope: string;
          CreatedAt?: string;
          Options?: object;
          UsageData?: { Size: number };
        }>(m.source);
        const writers = volumeUse(all, m.source)
          .filter((w) => !['exited', 'created', 'dead'].includes(w.state))
          .map((w) => w.name);
        const copyable =
          v.Name === m.source &&
          v.Driver === 'local' &&
          v.Scope === 'local' &&
          !Object.keys(v.Options ?? {}).length &&
          containers.some((c) => c.mounts.some((m) => m.source === v.Name && m.kind === 'named'));
        identities.push([v.Name, v.CreatedAt]);
        volumes.push({
          name: m.source,
          driver: v.Driver,
          copyable,
          writers,
          consumers: all
            .filter((c) => c.Mounts?.some((m) => m.Type === 'volume' && m.Name === v.Name))
            .map((c) => ({
              name: c.Names[0]?.replace(/^\//, '') || c.Id,
              state: c.State,
              writable: !!c.Mounts?.some((m) => m.Type === 'volume' && m.Name === v.Name && m.RW),
            }))
            .sort((a, b) => a.name.localeCompare(b.name)),
          estimatedBytes: v.UsageData && v.UsageData.Size >= 0 ? v.UsageData.Size : undefined,
        });
        if (requested.has(m.source)) {
          if (!copyable) blocks.push(m.source + ' 仅支持映射');
          if (writers.length) blocks.push(m.source + ' 正被写入：' + writers.join('、'));
          if (!input.quiesced) blocks.push('请确认已安排停写窗口');
        }
      }
  }
  check(
    input.volumes.every((v) => volumes.some((x) => x.name === v)),
    '所选卷不属于这些容器',
  );
  const manifest: Manifest = {
    version: 1,
    created: 0,
    engine,
    containers,
    volumes,
    images,
    networks,
  };
  const fingerprint = hash([
    { ...manifest, volumes: volumes.map((v) => ({ ...v, estimatedBytes: undefined })) },
    input,
    identities,
  ]);
  if (estimate && volumes.some((v) => v.estimatedBytes === undefined)) {
    try {
      const usage = await e.json<{ Volumes?: { Name: string; UsageData?: { Size: number } }[] }>(
        '/system/df?type=volume',
      );
      for (const v of volumes) {
        const size = usage.Volumes?.find((x) => x.Name === v.name)?.UsageData?.Size;
        if (size !== undefined && size >= 0) v.estimatedBytes = size;
      }
    } catch {
      e.signal.throwIfAborted();
    }
  }
  return { manifest, blocks, fingerprint };
}
