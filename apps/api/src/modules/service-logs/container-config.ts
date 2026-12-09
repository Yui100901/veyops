import { dump } from 'js-yaml';
import { shellQuote } from '../pipelines/pipeline.validation';
import type { DockerEngine } from '../../infrastructure/docker/engine';
import { containerPath } from '../../infrastructure/docker/containers';

interface Config {
  Image: string;
  User?: string;
  WorkingDir?: string;
  Env?: string[];
  Labels?: Record<string, string>;
  Entrypoint?: string[] | null;
  Cmd?: string[] | null;
  Tty?: boolean;
  OpenStdin?: boolean;
  Healthcheck?: {
    Test?: string[];
    Interval?: number;
    Timeout?: number;
    StartPeriod?: number;
    Retries?: number;
  };
}
interface Inspect {
  Id: string;
  Name: string;
  Image: string;
  Config: Config;
  HostConfig: {
    RestartPolicy?: { Name: string; MaximumRetryCount: number };
    Memory?: number;
    NanoCpus?: number;
    PortBindings?: Record<string, { HostIp: string; HostPort: string }[] | null>;
    Privileged?: boolean;
    AutoRemove?: boolean;
    ReadonlyRootfs?: boolean;
    CapAdd?: string[];
    Devices?: unknown[];
    SecurityOpt?: string[];
    NetworkMode?: string;
  };
  Mounts?: {
    Type: string;
    Name?: string;
    Source: string;
    Destination: string;
    RW: boolean;
    Propagation?: string;
  }[];
  NetworkSettings?: { Networks?: Record<string, { Aliases?: string[] | null }> };
}

const hidden = '<需补填>';
function argv(value: string[] | null | undefined, inherited: string[] | null | undefined) {
  if (JSON.stringify(value ?? null) === JSON.stringify(inherited ?? null)) return undefined;
  return (value ?? []).map((v) =>
    /^(--(?:help|version|port|config)|-[ceg]|sh|bash|node|nginx|sleep|python3|java|server)$/.test(v)
      ? v
      : hidden,
  );
}
const ordered = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);
function envMap(values: string[] = []) {
  return new Map(
    values.map((s) => {
      const i = s.indexOf('=');
      return i < 0 ? [s, ''] : [s.slice(0, i), s.slice(i + 1)];
    }),
  );
}

export function containerConfig(c: Inspect, defaults: Partial<Config> = {}) {
  const cfg = c.Config,
    host = c.HostConfig,
    name = c.Name.replace(/^\//, '');
  const notes: string[] = [];
  const inherited = envMap(defaults.Env);
  const environment = Object.fromEntries(
    [...envMap(cfg.Env)]
      .filter(([k, v]) => inherited.get(k) !== v)
      .sort(([a], [b]) => ordered(a, b))
      .map(([k, v]) => [k, v === '' ? '' : hidden]),
  );
  const labels = Object.fromEntries(
    Object.entries(cfg.Labels ?? {})
      .filter(([k, v]) => !k.startsWith('com.docker.compose.') && defaults.Labels?.[k] !== v)
      .sort(([a], [b]) => ordered(a, b))
      .map(([k, v]) => [k, v === '' ? '' : hidden]),
  );
  const entrypoint = argv(cfg.Entrypoint, defaults.Entrypoint),
    command = argv(cfg.Cmd, entrypoint !== undefined ? undefined : defaults.Cmd);
  const health = cfg.Healthcheck;
  const test =
    health?.Test && JSON.stringify(health.Test) !== JSON.stringify(defaults.Healthcheck?.Test)
      ? [
          ['NONE', 'CMD', 'CMD-SHELL'].includes(health.Test[0] ?? '') ? health.Test[0]! : hidden,
          ...(argv(health.Test.slice(1), undefined) ?? []),
        ]
      : undefined;
  if (
    Object.values(environment).includes(hidden) ||
    Object.values(labels).includes(hidden) ||
    [...(entrypoint ?? []), ...(command ?? []), ...(test ?? [])].includes(hidden)
  )
    notes.push('需补填的配置已脱敏。两个占位值不能用于判断原值相同。');
  if (host.Privileged || host.CapAdd?.length || host.Devices?.length || host.SecurityOpt?.length)
    notes.push('额外权限、设备或安全策略需要人工核对。');
  if (host.AutoRemove) notes.push('源容器开启自动删除。');
  const extra = host as unknown as Record<string, unknown>;
  const unsupported = [
    'Tmpfs',
    'Ulimits',
    'Sysctls',
    'Dns',
    'DnsSearch',
    'ExtraHosts',
    'GroupAdd',
    'VolumesFrom',
    'CapDrop',
    'DeviceRequests',
    'Binds',
    'IpcMode',
    'PidMode',
    'UsernsMode',
    'UTSMode',
    'LogConfig',
    'PidsLimit',
    'CpuQuota',
    'CpuPeriod',
    'CpusetCpus',
    'MemorySwap',
    'OomKillDisable',
  ].filter((key) => {
    const value = extra[key];
    if (key === 'Binds') return false;
    if (key === 'IpcMode' && value === 'private') return false;
    if (
      key === 'LogConfig' &&
      value &&
      typeof value === 'object' &&
      'Config' in value &&
      Object.keys(value.Config ?? {}).length === 0 &&
      'Type' in value &&
      value.Type === 'json-file'
    )
      return false;
    return value && (typeof value !== 'object' || Object.keys(value).length !== 0);
  });
  if (unsupported.length) notes.push('需人工核对的宿主配置：' + unsupported.join('、'));
  const restart = host.RestartPolicy;
  const ports = Object.entries(host.PortBindings ?? {})
    .flatMap(([key, list]) => {
      const [target, protocol] = key.split('/');
      return (list ?? []).map((p) => ({
        target: Number(target),
        protocol: protocol ?? 'tcp',
        ip: p.HostIp || '',
        published: p.HostPort || '',
      }));
    })
    .sort((a, b) => ordered(JSON.stringify(a), JSON.stringify(b)));
  const mounts = (c.Mounts ?? [])
    .map((m) => ({
      type: m.Type,
      source: m.Type === 'volume' ? (m.Name ?? '') : m.Type === 'bind' ? m.Source : '',
      target: m.Destination,
      readOnly: !m.RW,
      propagation: m.Propagation || '',
    }))
    .sort((a, b) => ordered(a.target, b.target));
  if (mounts.length) notes.push('卷和挂载只记录引用；跨服务器使用前需另行准备数据。');
  const networks = Object.fromEntries(
    Object.entries(c.NetworkSettings?.Networks ?? {})
      .sort(([a], [b]) => ordered(a, b))
      .map(([k, v]) => [
        k,
        [
          ...new Set(
            (v.Aliases ?? []).filter((a) => a !== name && a !== c.Id && a !== c.Id.slice(0, 12)),
          ),
        ].sort(),
      ]),
  );
  return {
    name,
    image: cfg.Image,
    imageId: c.Image,
    project: cfg.Labels?.['com.docker.compose.project'] ?? '',
    user: cfg.User || '',
    workingDirectory: cfg.WorkingDir || '',
    entrypoint,
    command,
    environment,
    labels,
    ports,
    mounts,
    networks,
    networkMode: host.NetworkMode || '',
    restart:
      restart?.Name === 'on-failure' && restart.MaximumRetryCount
        ? 'on-failure:' + restart.MaximumRetryCount
        : restart?.Name || 'no',
    memory: host.Memory || 0,
    cpus: (host.NanoCpus || 0) / 1e9,
    readOnly: !!host.ReadonlyRootfs,
    tty: !!cfg.Tty,
    stdin: !!cfg.OpenStdin,
    health:
      health && JSON.stringify(health) !== JSON.stringify(defaults.Healthcheck)
        ? {
            ...(test && { test }),
            interval: health.Interval,
            timeout: health.Timeout,
            startPeriod: health.StartPeriod,
            retries: health.Retries,
          }
        : undefined,
    notes,
  };
}
export type ContainerConfig = ReturnType<typeof containerConfig>;
export async function readContainerConfig(engine: DockerEngine, id: string) {
  const c = await engine.json<Inspect>(containerPath(id) + '/json');
  if (c.Id !== id || !/^sha256:[a-f0-9]{64}$/.test(c.Image)) throw Error('容器或镜像身份已变化');
  const img = await engine.json<{ Id: string; Config?: Config }>(
    '/images/' + encodeURIComponent(c.Image) + '/json',
  );
  if (img.Id !== c.Image) throw Error('镜像身份已变化');
  return containerConfig(c, img.Config);
}

export function exportConfigs(items: ContainerConfig[]) {
  const volumes: Record<string, { external: boolean; name: string }> = Object.create(null);
  const networks: Record<string, { external: boolean; name: string }> = Object.create(null);
  const services: Record<string, Record<string, unknown>> = Object.create(null);
  const runs: string[] = [];
  const notes = new Set<string>();
  for (const c of items) {
    for (const note of c.notes) notes.add(c.name + ' · ' + note);
    const svc: Record<string, unknown> = { image: c.imageId, container_name: c.name };
    const args = ['docker', 'run', '--name', c.name];
    if (c.command) svc.command = c.command;
    if (c.entrypoint) {
      svc.entrypoint = c.entrypoint;
      if (c.entrypoint.length) args.push('--entrypoint', c.entrypoint[0]!);
      else args.push('--entrypoint', '');
    }
    for (const [key, flag, value] of [
      ['user', '--user', c.user],
      ['working_dir', '--workdir', c.workingDirectory],
      ['restart', '--restart', c.restart],
    ] as const)
      if (value) {
        svc[key] = value;
        args.push(flag, value);
      }
    if (c.readOnly) {
      svc.read_only = true;
      args.push('--read-only');
    }
    if (c.tty) {
      svc.tty = true;
      args.push('--tty');
    }
    if (c.stdin) {
      svc.stdin_open = true;
      args.push('--interactive');
    }
    if (c.memory) {
      svc.mem_limit = c.memory;
      args.push('--memory', String(c.memory));
    }
    if (c.cpus) {
      svc.cpus = c.cpus;
      args.push('--cpus', String(c.cpus));
    }
    for (const [key, flag, map] of [
      ['environment', '--env', c.environment],
      ['labels', '--label', c.labels],
    ] as const)
      if (Object.keys(map).length) {
        svc[key] = map;
        for (const [k, v] of Object.entries(map)) args.push(flag, k + '=' + v);
      }
    if (c.ports.length)
      svc.ports = c.ports.map((p) => {
        const ip = p.ip.includes(':') ? '[' + p.ip + ']' : p.ip;
        args.push(
          '--publish',
          (ip ? ip + ':' : '') +
            (p.published ? p.published + ':' : ip ? ':' : '') +
            p.target +
            '/' +
            p.protocol,
        );
        return {
          target: p.target,
          protocol: p.protocol,
          ...(p.ip && { host_ip: p.ip }),
          ...(p.published && { published: p.published }),
        };
      });
    const mounts = [];
    for (const m of c.mounts) {
      if (!['volume', 'bind', 'tmpfs'].includes(m.type)) {
        notes.add(c.name + ' · 挂载类型需人工配置：' + m.type);
        continue;
      }
      let source = m.source;
      if (m.type === 'volume' && source) {
        const key = 'volume_' + Object.keys(volumes).length;
        const existing = Object.keys(volumes).find((k) => volumes[k]!.name === source);
        if (!existing) volumes[key] = { external: true, name: source };
        source = existing ?? key;
      }
      mounts.push({
        type: m.type,
        ...(source && { source }),
        target: m.target,
        read_only: m.readOnly,
        ...(m.type === 'bind' && m.propagation && { bind: { propagation: m.propagation } }),
      });
      if ([m.source, m.target].some((s) => s.includes(',') || s.includes('"'))) {
        notes.add(c.name + ' · 含特殊分隔符的挂载请使用 Compose 草稿');
        continue;
      }
      args.push(
        '--mount',
        [
          'type=' + m.type,
          ...(m.source ? ['source=' + m.source] : []),
          'target=' + m.target,
          ...(m.readOnly ? ['readonly'] : []),
          ...(m.type === 'bind' && m.propagation ? ['bind-propagation=' + m.propagation] : []),
        ].join(','),
      );
    }
    if (mounts.length) svc.volumes = mounts;
    const mode = c.networkMode;
    if (
      ['host', 'none'].includes(mode) ||
      mode.startsWith('container:') ||
      (mode === 'bridge' && Object.keys(c.networks).every((n) => n === 'bridge'))
    ) {
      svc.network_mode = mode;
      args.push('--network', mode);
    } else if (Object.keys(c.networks).length) {
      const attached: Record<string, unknown> = {};
      for (const [name, aliases] of Object.entries(c.networks)) {
        const existing = Object.keys(networks).find((k) => networks[k]!.name === name);
        const key = existing ?? 'net_' + Object.keys(networks).length;
        networks[key] = { name, external: true };
        attached[key] = aliases.length ? { aliases } : {};
        args.push('--network', name);
        if (aliases.length) notes.add(c.name + ' · 网络别名请使用 Compose 草稿');
      }
      svc.networks = attached;
    }
    if (c.health) {
      const h = c.health;
      svc.healthcheck = {
        ...(h.test && { test: h.test }),
        ...(h.interval && { interval: h.interval + 'ns' }),
        ...(h.timeout && { timeout: h.timeout + 'ns' }),
        ...(h.startPeriod && { start_period: h.startPeriod + 'ns' }),
        ...(h.retries && { retries: h.retries }),
      };
      notes.add(c.name + ' · 自定义健康检查请核对 Compose 草稿');
    }
    args.push(c.imageId, ...(c.entrypoint?.slice(1) ?? []), ...(c.command ?? []));
    const key = c.name;
    if (Object.hasOwn(services, key)) throw Error('同一导出内的容器名称必须唯一');
    services[key] = svc;
    runs.push(args.map(shellQuote).join(' '));
  }
  const model = {
    services,
    ...(Object.keys(volumes).length && { volumes }),
    ...(Object.keys(networks).length && { networks }),
  };
  const escaped = JSON.parse(
    JSON.stringify(model, (_k, v) => (typeof v === 'string' ? v.replaceAll('$', '$$$$') : v)),
  );
  return {
    run: runs.join('\n\n'),
    compose: dump(escaped, { noRefs: true, lineWidth: -1 }),
    notes: [...notes],
  };
}
