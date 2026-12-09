import { CORE_SCHEMA, load, mergeTag } from 'js-yaml';
import { isIP } from 'node:net';
type Dict = Record<string, unknown>;
function invalid(field: string): never {
  throw Error('不支持或无效的 Compose 字段：' + field);
}
function object(value: unknown, path: string): Dict {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) invalid(path);
  return value as Dict;
}
function fields(value: unknown, path: string, keys: string[]) {
  const obj = object(value, path);
  for (const key of Object.keys(obj)) if (!keys.includes(key)) invalid(path + '.' + key);
  return obj;
}
const keyName = /^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/;
function list(value: unknown, path: string): string[] {
  if (!Array.isArray(value) || !value.every((v) => typeof v === 'string')) invalid(path);
  return value;
}
function stringMap(value: unknown, path: string, env: Record<string, string> = {}) {
  const entries: [string, unknown][] = Array.isArray(value)
    ? list(value, path).map((line) => {
        const at = line.indexOf('=');
        return at < 0 ? [line, null] : [line.slice(0, at), line.slice(at + 1)];
      })
    : Object.entries(object(value, path));
  const result: Record<string, string> = Object.create(null);
  for (const [key, v] of entries) {
    if (!key || key.includes('=')) invalid(path);
    if (v === null) {
      if (Object.hasOwn(env, key)) result[key] = env[key];
    } else if (['string', 'number', 'boolean'].includes(typeof v)) result[key] = String(v);
    else invalid(path + '.' + key);
  }
  return result;
}
function interpolate(text: string, env: Record<string, string>, path: string) {
  return text.replace(
    /\$\$|\$\{([^{}]*)\}|\$([a-zA-Z_][a-zA-Z0-9_]*)|\$\{/g,
    (match, expression: string | undefined, simple: string | undefined) => {
      if (match === '$$') return '$';
      if (simple) return Object.hasOwn(env, simple) ? env[simple] : '';
      const parts = expression?.match(/^([_a-zA-Z][_a-zA-Z0-9]*)(:?[-?+])?(.*)$/);
      if (!parts || (!parts[2] && parts[3])) invalid(path);
      const [, key, op, fallback] = parts;
      const value = Object.hasOwn(env, key) ? env[key] : undefined;
      const set = value !== undefined && (!op?.startsWith(':') || value !== '');
      if (!op) return value ?? '';
      if (op.endsWith('?') && !set) throw Error(path + ' 缺少变量 ' + key);
      if (op.endsWith('+')) return set ? fallback : '';
      return set ? value! : fallback;
    },
  );
}
function expand(
  v: unknown,
  env: Record<string, string>,
  path: string,
  depth = 0,
  budget = { entries: 0, bytes: 0 },
): unknown {
  if (depth > 40 || ++budget.entries > 16384) invalid(path);
  if (typeof v === 'string') {
    const result = interpolate(v, env, path);
    budget.bytes += Buffer.byteLength(result);
    if (budget.bytes > 2 * 1024 * 1024 || result.includes('\0')) invalid(path);
    return result;
  }
  if (Array.isArray(v)) return v.map((x, i) => expand(x, env, path + '.' + i, depth + 1, budget));
  if (v && typeof v === 'object')
    return Object.fromEntries(
      Object.entries(v).map(([k, x]) => [k, expand(x, env, path + '.' + k, depth + 1, budget)]),
    );
  return v;
}
export interface ComposeResource {
  key: string;
  name: string;
  external: boolean;
  driver?: string;
}
type Condition = 'service_started' | 'service_healthy' | 'service_completed_successfully';
export interface ComposeService {
  name: string;
  image: string;
  spec: Dict;
  depends: Record<string, Condition>;
}
export interface ComposePlan {
  project: string;
  services: ComposeService[];
  networks: ComposeResource[];
  volumes: ComposeResource[];
}
function resources(input: unknown, project: string, path: string): ComposeResource[] {
  return Object.entries(object(input ?? {}, path)).map(([key, val]) => {
    if (!keyName.test(key)) invalid(path + '.' + key);
    const def = fields(val ?? {}, path + '.' + key, ['name', 'driver', 'external']);
    if (
      (def.external !== undefined && typeof def.external !== 'boolean') ||
      (def.driver && (def.external || typeof def.driver !== 'string'))
    )
      invalid(path + '.' + key);
    const name = def.name ?? (def.external ? key : project + '_' + key);
    if (typeof name !== 'string' || !keyName.test(name)) invalid(path + '.' + key + '.name');
    return { key, name, external: def.external === true, driver: def.driver as string | undefined };
  });
}
function healthConfig(value: unknown, path: string) {
  const h = fields(value, path, [
    'test',
    'interval',
    'timeout',
    'retries',
    'start_period',
    'disable',
  ]);
  const result: Dict = {};
  if ('disable' in h && typeof h.disable !== 'boolean') invalid(path + '.disable');
  if (h.disable) return { Test: ['NONE'] };
  if (h.test !== undefined) {
    const test = typeof h.test === 'string' ? ['CMD-SHELL', h.test] : list(h.test, path + '.test');
    if (!['NONE', 'CMD', 'CMD-SHELL'].includes(test[0])) invalid(path + '.test');
    result.Test = test;
  }
  for (const [field, key] of [
    ['interval', 'Interval'],
    ['timeout', 'Timeout'],
    ['start_period', 'StartPeriod'],
  ]) {
    if (h[field] === undefined) continue;
    const parts = String(h[field]).match(/^(\d+(?:\.\d+)?)(ns|us|ms|s|m|h)$/);
    if (!parts) invalid(path + '.' + field);
    const n =
      Number(parts[1]) * { ns: 1, us: 1000, ms: 1e6, s: 1e9, m: 60e9, h: 3600e9 }[parts[2]]!;
    if (!Number.isSafeInteger(n)) invalid(path + '.' + field);
    result[key] = n;
  }
  if (h.retries !== undefined) {
    if (!Number.isInteger(h.retries) || Number(h.retries) < 0) invalid(path + '.retries');
    result.Retries = h.retries;
  }
  return result;
}
// Compose scalar commands are split as words. Shell operators are literal arguments.
function argv(value: unknown, path: string): string[] {
  if (typeof value !== 'string') return list(value, path);
  const words: string[] = [];
  let current = '',
    quote = '',
    started = false;
  for (let i = 0; i < value.length; i++) {
    const ch = value[i];
    if (ch === '\\' && quote !== "'") {
      if (++i >= value.length) invalid(path);
      const next = value[i];
      if (quote === '"' && !['"', '\\', '$', '`', '\n'].includes(next)) current += '\\';
      if (next !== '\n') current += next;
      started = true;
    } else if (quote) {
      if (ch === quote) quote = '';
      else current += ch;
    } else if (ch === '"' || ch === "'") {
      quote = ch;
      started = true;
    } else if (/\s/.test(ch)) {
      if (started) {
        words.push(current);
        current = '';
        started = false;
      }
    } else {
      current += ch;
      started = true;
    }
  }
  if (quote) invalid(path);
  if (started) words.push(current);
  return words;
}
function compileService(
  name: string,
  data: unknown,
  plan: ComposePlan,
  env: Record<string, string>,
): ComposeService {
  const path = 'services.' + name;
  if (!keyName.test(name)) invalid(path);
  const s = fields(data, path, [
    'image',
    'command',
    'entrypoint',
    'environment',
    'ports',
    'expose',
    'volumes',
    'networks',
    'depends_on',
    'healthcheck',
    'restart',
    'labels',
    'working_dir',
    'user',
    'hostname',
    'read_only',
    'init',
    'tty',
    'stdin_open',
  ]);
  if (typeof s.image !== 'string' || !s.image || /[\s\0]/.test(s.image)) invalid(path + '.image');
  const spec: Dict = {},
    host: Dict = {};
  spec.HostConfig = host;
  for (const [field, key] of [
    ['command', 'Cmd'],
    ['entrypoint', 'Entrypoint'],
  ]) {
    if (s[field] != null) spec[key] = argv(s[field], path + '.' + field);
  }
  for (const [field, key] of [
    ['working_dir', 'WorkingDir'],
    ['user', 'User'],
    ['hostname', 'Hostname'],
  ])
    if (s[field] !== undefined) {
      if (typeof s[field] !== 'string') invalid(path + '.' + field);
      spec[key] = s[field];
    }
  for (const [field, where, key] of [
    ['read_only', host, 'ReadonlyRootfs'],
    ['init', host, 'Init'],
    ['tty', spec, 'Tty'],
    ['stdin_open', spec, 'OpenStdin'],
  ] as const)
    if (s[field] !== undefined) {
      if (typeof s[field] !== 'boolean') invalid(path + '.' + field);
      where[key] = s[field];
    }
  const labels = stringMap(s.labels ?? {}, path + '.labels');
  if (
    Object.keys(labels).some(
      (k) => k.startsWith('com.docker.compose.') || k.startsWith('io.veyops.'),
    )
  )
    invalid(path + '.labels');
  spec.Labels = {
    ...labels,
    'com.docker.compose.project': plan.project,
    'com.docker.compose.service': name,
    'com.docker.compose.oneoff': 'False',
    'com.docker.compose.container-number': '1',
    'io.veyops.compose.managed': '1',
  };
  spec.Env = Object.entries(stringMap(s.environment ?? {}, path + '.environment', env)).map(
    ([k, v]) => k + '=' + v,
  );
  if (s.healthcheck !== undefined)
    spec.Healthcheck = healthConfig(s.healthcheck, path + '.healthcheck');
  if (s.restart !== undefined) {
    const m = String(s.restart).match(/^(no|always|unless-stopped|on-failure)(?::(\d+))?$/);
    if (!m || (m[2] && m[1] !== 'on-failure')) invalid(path + '.restart');
    host.RestartPolicy = { Name: m[1], MaximumRetryCount: Number(m[2] ?? 0) };
  }
  const ports: Record<string, object[]> = {},
    expose: Record<string, object> = {};
  for (const field of ['expose', 'ports']) {
    const values = s[field] ?? [];
    if (!Array.isArray(values)) invalid(path + '.' + field);
    for (const raw of values) {
      const m = String(raw).match(
        /^(?:(?:([\d.]+|\[[\da-fA-F:]+\]):)?(\d*):)?(\d+)(?:\/(tcp|udp|sctp))?$/,
      );
      if (
        !m ||
        Number(m[3]) < 1 ||
        Number(m[3]) > 65535 ||
        Number(m[2]) > 65535 ||
        (field === 'expose' && m[2] !== undefined)
      )
        invalid(path + '.' + field);
      const ip = (m[1] ?? '').replace(/^\[|\]$/g, '');
      if (ip && !isIP(ip)) invalid(path + '.' + field);
      const key = m[3] + '/' + (m[4] ?? 'tcp');
      expose[key] = {};
      if (field === 'ports') (ports[key] ??= []).push({ HostIp: ip, HostPort: m[2] ?? '' });
    }
  }
  spec.ExposedPorts = expose;
  host.PortBindings = ports;
  const mounts = s.volumes ?? [];
  if (!Array.isArray(mounts)) invalid(path + '.volumes');
  host.Mounts = mounts.map((raw, i) => {
    const p = path + '.volumes.' + i;
    const parts = typeof raw === 'string' ? raw.split(':') : undefined;
    if (parts?.length === 1 && parts[0].startsWith('/'))
      return { Type: 'volume', Target: parts[0], ReadOnly: false };
    if (
      parts &&
      (parts.length < 2 || parts.length > 3 || (parts[2] && !['rw', 'ro'].includes(parts[2])))
    )
      invalid(p);
    const def = parts
      ? { type: 'volume', source: parts[0], target: parts[1], read_only: parts[2] === 'ro' }
      : fields(raw, p, ['type', 'source', 'target', 'read_only']);
    const volume = plan.volumes.find((v) => v.key === def.source);
    if (
      !['volume', 'tmpfs'].includes(String(def.type)) ||
      (def.type === 'volume' && !volume) ||
      (def.type === 'tmpfs' && def.source) ||
      typeof def.target !== 'string' ||
      !def.target.startsWith('/') ||
      (def.read_only !== undefined && typeof def.read_only !== 'boolean')
    )
      invalid(p);
    return {
      Type: def.type,
      Target: def.target,
      ReadOnly: def.read_only === true,
      ...(volume && { Source: volume.name }),
    };
  });
  const requestedNetworks = Array.isArray(s.networks)
    ? Object.fromEntries(list(s.networks, path + '.networks').map((n) => [n, null]))
    : object(s.networks ?? { default: null }, path + '.networks');
  if (!Object.keys(requestedNetworks).length) invalid(path + '.networks');
  const endpoints = Object.fromEntries(
    Object.entries(requestedNetworks).map(([key, options]) => {
      const n = plan.networks.find((v) => v.key === key);
      if (!n) invalid(path + '.networks.' + key);
      const opts = fields(options ?? {}, path + '.networks.' + key, ['aliases']);
      return [
        n.name,
        { Aliases: [name, ...list(opts.aliases ?? [], path + '.networks.' + key + '.aliases')] },
      ];
    }),
  );
  host.NetworkMode = Object.keys(endpoints)[0];
  spec.NetworkingConfig = { EndpointsConfig: endpoints };
  const deps: Record<string, Condition> = Object.create(null);
  if (Array.isArray(s.depends_on))
    for (const key of list(s.depends_on, path + '.depends_on')) deps[key] = 'service_started';
  else
    for (const [key, conf] of Object.entries(object(s.depends_on ?? {}, path + '.depends_on'))) {
      const condition = fields(conf, path + '.depends_on.' + key, ['condition']).condition;
      if (
        !['service_started', 'service_healthy', 'service_completed_successfully'].includes(
          String(condition),
        )
      )
        invalid(path + '.depends_on.' + key);
      deps[key] = condition as Condition;
    }
  return { name, image: s.image, spec, depends: deps };
}
export function composePlan(
  text: string,
  project: string,
  env: Record<string, string>,
): ComposePlan {
  if (!keyName.test(project) || Buffer.byteLength(text) > 256 * 1024) invalid('project');
  const config = fields(
    expand(
      load(text, { schema: CORE_SCHEMA.withTags(mergeTag), maxAliases: 32, maxDepth: 40 }),
      env,
      'compose',
    ),
    'compose',
    ['version', 'services', 'volumes', 'networks', 'name'],
  );
  const nodes = object(config.services, 'services');
  if (!Object.keys(nodes).length || Object.keys(nodes).length > 64) invalid('services');
  const plan: ComposePlan = {
    project,
    services: [],
    networks: resources(config.networks, project, 'networks'),
    volumes: resources(config.volumes, project, 'volumes'),
  };
  if (
    !plan.networks.some((n) => n.key === 'default') &&
    Object.values(nodes).some((v) => !object(v, 'services').networks)
  )
    plan.networks.push({ name: project + '_default', key: 'default', external: false });
  const services = new Map(
    Object.entries(nodes).map(([name, data]) => [name, compileService(name, data, plan, env)]),
  );
  const visiting = new Set<string>(),
    done = new Set<string>();
  function add(name: string) {
    if (done.has(name)) return;
    const s = services.get(name);
    if (!s || visiting.has(name)) invalid('services.' + name + '.depends_on');
    visiting.add(name);
    for (const dep of Object.keys(s.depends)) add(dep);
    visiting.delete(name);
    done.add(name);
    plan.services.push(s);
  }
  for (const name of services.keys()) add(name);
  return plan;
}
