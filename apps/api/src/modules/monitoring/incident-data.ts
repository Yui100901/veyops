import { isIP } from 'node:net';
function numeric(v: unknown, max = Number.MAX_SAFE_INTEGER, integer = true): number {
  if (
    typeof v !== 'number' ||
    !Number.isFinite(v) ||
    v < 0 ||
    v > max ||
    (integer && !Number.isSafeInteger(v))
  )
    throw new Error('invalid metric');
  return v;
}
function label(v: unknown, max: number) {
  if (typeof v !== 'string' || v.length > max) throw new Error('invalid label');
  return v.replace(/[\u0000-\u001f\u007f]/gu, ' ');
}
function address(v: unknown) {
  if (typeof v !== 'string' || !isIP(v)) throw new Error('invalid address');
  return v;
}
function record(v: unknown) {
  if (typeof v !== 'object' || !v || Array.isArray(v)) throw new Error('invalid object');
  return v as Record<string, unknown>;
}
function list<T>(v: unknown, limit: number, parse: (r: Record<string, unknown>) => T) {
  if (!Array.isArray(v) || v.length > limit) throw new Error('invalid list');
  return v.map((x) => parse(record(x)));
}
function identity(r: Record<string, unknown>) {
  return {
    pid: numeric(r.pid, 4194304),
    startTicks: numeric(r.startTicks),
    name: label(r.name, 80),
  };
}
const reasons = [
  'PROCESS_LIMIT',
  'PROCESS_PARTIAL',
  'PORT_LIMIT',
  'PORT_PARTIAL',
  'OWNER_LIMIT',
  'OWNER_PARTIAL',
  'DOCKER_LIMIT',
  'DOCKER_PARTIAL',
];
const container = /^[a-f0-9]{64}$/;
export function parseIncident(raw: string) {
  const r = record(JSON.parse(raw));
  const process = (p: Record<string, unknown>, cpu: boolean) => {
    const runtime = p.runtime === null ? null : label(p.runtime, 180);
    if (runtime && !container.test(runtime) && !/^[-\w@:.\\]+\.service$/.test(runtime))
      throw new Error('invalid runtime');
    return { ...identity(p), value: numeric(p.value, Number.MAX_SAFE_INTEGER, !cpu), runtime };
  };
  if (!Array.isArray(r.notes) || !r.notes.every((n) => reasons.includes(n)))
    throw new Error('invalid coverage');
  return {
    intervalMs: numeric(r.intervalMs, 15000),
    notes: [...new Set<string>(r.notes)],
    cpu: list(r.cpu, 20, (p) => process(p, true)),
    rss: list(r.rss, 20, (p) => process(p, false)),
    ports: list(r.ports, 256, (p) => {
      if (!['tcp', 'tcp6', 'udp', 'udp6'].includes(String(p.protocol)))
        throw new Error('invalid protocol');
      return {
        protocol: String(p.protocol),
        address: address(p.address),
        port: numeric(p.port, 65535),
        owner: p.owner === null ? null : identity(record(p.owner)),
      };
    }),
    docker: list(r.docker, 256, (p) => {
      const id = label(p.id, 64),
        spec = label(p.spec, 12);
      if (
        !container.test(id) ||
        !/^\d{1,5}\/(tcp|udp|sctp)$/.test(spec) ||
        Number(spec.split('/')[0]) > 65535
      )
        throw new Error('invalid Docker reference');
      return {
        id,
        name: label(p.name, 100),
        spec,
        address: p.address === null || p.address === '' ? null : address(p.address),
        port: p.port === null ? null : numeric(p.port, 65535),
      };
    }),
  };
}
