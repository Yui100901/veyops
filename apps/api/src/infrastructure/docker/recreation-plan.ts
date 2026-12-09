import { createHash } from 'node:crypto';
import { DockerResources } from './resources';

export const recreationOwner = 'io.veyops.recreation';
type Settings = Record<string, unknown>;
type Mount = { Type: string; Source: string; Name?: string; Destination: string; RW: boolean };
type Binding = { HostIp: string; HostPort: string };
type Endpoint = {
  NetworkID: string;
  Aliases?: string[] | null;
  IPAMConfig?: Settings | null;
  DriverOpts?: Settings | null;
  Links?: string[] | null;
  GwPriority?: number;
};
export interface RecreationInspect {
  Id: string;
  Name: string;
  Image: string;
  RestartCount: number;
  Config: Settings & {
    Image: string;
    Hostname?: string;
    Domainname?: string;
    Labels?: Record<string, string>;
    Volumes?: Settings;
    Healthcheck?: { Test?: string[] };
  };
  HostConfig: Settings & {
    AutoRemove?: boolean;
    NetworkMode?: string;
    VolumesFrom?: string[];
    Links?: string[];
    Binds?: string[];
    Mounts?: {
      Type: string;
      Source?: string;
      Target: string;
      ReadOnly?: boolean;
      VolumeOptions?: Settings;
    }[];
    PortBindings?: Record<string, Binding[]>;
    RestartPolicy?: { Name: string; MaximumRetryCount: number };
    PublishAllPorts?: boolean;
  };
  Mounts: Mount[];
  NetworkSettings: { Networks: Record<string, Endpoint>; Ports: Record<string, Binding[] | null> };
  State: {
    Status: string;
    StartedAt: string;
    FinishedAt: string;
    Health?: { Status: string };
    Running: boolean;
  };
}
export class RecreationError extends Error {}
function check(ok: unknown, message: string): asserts ok {
  if (!ok) throw new RecreationError(message);
}
export function immutableRef(value: string) {
  return /^(?:(?:[a-z0-9][a-z0-9._:/-]*\/)?[a-z0-9][a-z0-9._/-]*@)?sha256:[a-f0-9]{64}$/.test(
    value,
  );
}
function hash(input: unknown) {
  const canonical = JSON.stringify(input, (_, v) =>
    v && typeof v === 'object' && !Array.isArray(v)
      ? Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : v,
  );
  return createHash('sha256').update(canonical).digest('hex');
}
export async function prepareRecreation(api: DockerResources, id: string, reference?: string) {
  const daemon = await api.info();
  const c = await api.container<RecreationInspect>(id);
  const name = c.Name.replace(/^\//, '');
  check(daemon.ID && c.Id === id && /^[a-zA-Z0-9][\w.-]*$/.test(name), '容器身份已变化');
  const host = c.HostConfig,
    config = c.Config,
    labels = config.Labels ?? {};
  check(
    !labels['com.docker.compose.project'] && !labels['com.docker.swarm.service.id'],
    '该实例由 Compose 或 Swarm 托管，请从项目发布操作',
  );
  check(!/^veyops-(?:previous|next)-/.test(name), '这是重建保留的实例，请先核对原操作记录');
  check(
    ['running', 'exited', 'created'].includes(c.State.Status),
    '仅支持运行中或已停止的独立容器',
  );
  check(!host.AutoRemove, '自动删除的容器无法作为恢复点');
  check(!host.ContainerIDFile && !config.MacAddress, '固定 MAC 地址或容器 ID 文件需要人工迁移');
  const stopTimeout = config.StopTimeout;
  check(
    c.State.Status !== 'running' ||
      typeof stopTimeout !== 'number' ||
      (stopTimeout >= 0 && stopTimeout <= 90),
    '该实例的停止超时超出可恢复执行窗口，请先停止容器后再重建',
  );
  const modes = [host.NetworkMode, host.PidMode, host.IpcMode];
  check(
    !modes.some((m) => typeof m === 'string' && m.startsWith('container:')) &&
      !host.Links?.length &&
      !host.VolumesFrom?.length,
    '容器共享命名空间、链接或继承卷，无法独立替换',
  );
  check(
    !host.PublishAllPorts &&
      !Object.values(host.PortBindings ?? {}).some(
        (bindings) => !bindings?.length || bindings.some((b) => !b.HostPort || b.HostPort === '0'),
      ),
    '动态发布的端口无法保证原映射，请先改为固定端口',
  );
  const requested = reference || c.Image;
  check(immutableRef(requested), '请选择本机镜像完整 ID 或含 sha256 digest 的引用');
  const image = await api.image<{ Id: string; Os: string; Config?: { Volumes?: Settings } }>(
    requested,
  );
  check(image.Os === 'linux' && /^sha256:[a-f0-9]{64}$/.test(image.Id), '无法解析本机 Linux 镜像');
  const actualMounts = [...(c.Mounts ?? [])].sort((a, b) =>
    a.Destination.localeCompare(b.Destination),
  );
  check(!requested.startsWith('sha256:') || requested === image.Id, '镜像 ID 与预览请求不符');
  const mounted = new Set(actualMounts.map((m) => m.Destination));
  check(
    Object.keys(image.Config?.Volumes ?? {}).every((p) => mounted.has(p)),
    '新镜像声明了源容器没有的卷，请先核对数据目录',
  );
  const mounts = structuredClone(host.Mounts ?? []);
  const binds = [...(host.Binds ?? [])];
  const volumeIdentities: unknown[] = [];
  for (const m of actualMounts) {
    check(['bind', 'volume', 'tmpfs'].includes(m.Type), '存在无法重挂的挂载类型');
    if (m.Type !== 'volume') continue;
    check(m.Name, '卷身份不明确');
    const v = await api.volume<{
      Name: string;
      Driver: string;
      CreatedAt?: string;
      Options?: Settings;
      Scope?: string;
    }>(m.Name);
    check(v.Name === m.Name, '引用的数据卷已变化');
    volumeIdentities.push([v.Name, v.Driver, v.CreatedAt, v.Options, v.Scope]);
    const spec = mounts.find((s) => s.Target === m.Destination);
    if (spec) {
      check(spec.Type === 'volume' && (!spec.Source || spec.Source === m.Name), '卷挂载已变化');
      spec.Source = m.Name;
      spec.VolumeOptions = { ...spec.VolumeOptions, NoCopy: true };
      continue;
    }
    const binding = m.Name + ':' + m.Destination;
    const named = binds.findIndex((b) => b === binding || b.startsWith(binding + ':'));
    if (named !== -1) {
      const flags = binds[named]!.slice(binding.length + 1)
        .split(',')
        .filter(Boolean);
      if (!flags.includes('nocopy')) flags.push('nocopy');
      binds[named] = binding + ':' + flags.join(',');
      continue;
    }
    // -v /path, image VOLUME, and --mount without a source allocate anonymous volumes.
    const anonymous = binds.findIndex(
      (b) =>
        b === m.Destination ||
        (b.startsWith(m.Destination + ':') &&
          b
            .slice(m.Destination.length + 1)
            .split(',')
            .every((flag) => ['ro', 'rw', 'nocopy'].includes(flag))),
    );
    if (anonymous !== -1) binds.splice(anonymous, 1);
    mounts.push({
      Type: 'volume',
      Source: m.Name,
      Target: m.Destination,
      ReadOnly: !m.RW,
      VolumeOptions: { NoCopy: true },
    });
  }
  const endpoints: Record<string, unknown> = Object.create(null);
  for (const [network, ep] of Object.entries(c.NetworkSettings.Networks ?? {})) {
    check(
      !ep.Links?.length && !Object.values(ep.IPAMConfig ?? {}).some(Boolean),
      '网络使用固定地址或容器链接，无法安全并存',
    );
    const n = await api.network<{ Id: string; Name: string }>(ep.NetworkID || network);
    check(
      !!n.Id && (!ep.NetworkID || n.Id === ep.NetworkID) && n.Name === network,
      '网络身份已变化',
    );
    const aliases = (ep.Aliases ?? []).filter((a) => a !== id && a !== id.slice(0, 12)).sort();
    endpoints[network] = {
      NetworkID: n.Id,
      ...(aliases.length && { Aliases: aliases }),
      ...(ep.DriverOpts && { DriverOpts: ep.DriverOpts }),
      ...(ep.GwPriority && { GwPriority: ep.GwPriority }),
    };
  }
  // A peer can refer to this container even when the original itself has no links.
  const peers = await api.containers<{ Id: string; HostConfig?: { NetworkMode?: string } }[]>(
    new URLSearchParams({ all: '1' }),
  );
  check(
    !peers.some(
      (p) => p.Id !== id && [id, name].some((v) => p.HostConfig?.NetworkMode === 'container:' + v),
    ),
    '其他容器共享此实例的网络命名空间',
  );
  const summary = {
    name,
    originalId: id,
    originalImage: c.Image,
    targetImage: image.Id,
    reference: requested,
    engineId: daemon.ID,
    wasRunning: c.State.Status === 'running',
    restartPolicy: {
      Name: host.RestartPolicy?.Name || 'no',
      MaximumRetryCount: host.RestartPolicy?.MaximumRetryCount ?? 0,
    },
    ports: Object.entries(host.PortBindings ?? {}).flatMap(([target, bs]) =>
      bs.map((b) => (b.HostIp || '*') + ':' + b.HostPort + ' → ' + target),
    ),
    mounts: actualMounts.map((m) => ({
      type: m.Type,
      name: m.Name ?? null,
      target: m.Destination,
      writable: m.RW,
    })),
    networks: Object.keys(endpoints),
    healthcheck:
      config.Healthcheck?.Test?.[0] && config.Healthcheck.Test[0] !== 'NONE' ? true : false,
  };
  const fingerprint = hash([
    daemon.ID,
    c.Id,
    c.Name,
    c.Config,
    c.HostConfig,
    c.Image,
    c.State.Status,
    c.State.StartedAt,
    c.State.FinishedAt,
    c.RestartCount,
    image.Id,
    actualMounts,
    volumeIdentities,
    endpoints,
    c.NetworkSettings.Ports,
  ]);
  const body = {
    ...config,
    Hostname: config.Hostname === id.slice(0, 12) ? '' : config.Hostname,
    Image: image.Id,
    HostConfig: { ...host, Binds: binds, Mounts: mounts },
    NetworkingConfig: { EndpointsConfig: endpoints },
  };
  return { summary, fingerprint, body };
}
export type RecreationSummary = Awaited<ReturnType<typeof prepareRecreation>>['summary'];
