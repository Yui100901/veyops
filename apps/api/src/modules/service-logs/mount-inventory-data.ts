type Obj = Record<string, unknown>;
function object(x: unknown) {
  if (!x || typeof x !== 'object' || Array.isArray(x)) throw Error('invalid object');
  return x as Obj;
}
function text(x: unknown, n: number) {
  if (x === null) return null;
  if (typeof x !== 'string' || x.length > n) throw Error('invalid text');
  return x;
}
function required(x: unknown, n: number) {
  const s = text(x, n);
  if (!s) throw Error('missing field');
  return s;
}
function rows<T>(x: unknown, limit: number, f: (r: Obj) => T) {
  if (!Array.isArray(x) || x.length > limit) throw Error('invalid list');
  return x.map((v) => f(object(v)));
}
const codes = [
  'CONTAINER_LIMIT',
  'CONTAINER_LIST',
  'CONTAINER_INSPECT',
  'VOLUME_LIMIT',
  'VOLUME_LIST',
  'VOLUME_INSPECT',
  'MOUNT_LIMIT',
  'INSPECT_PARTIAL',
  'OUTPUT_LIMIT',
];
export function parseMountInventory(raw: string) {
  const data = object(JSON.parse(raw));
  if (!Array.isArray(data.notes) || data.notes.some((n) => !codes.includes(n)))
    throw Error('invalid completeness');
  const containers = rows(data.containers, 256, (c) => {
    const id = required(c.id, 64);
    if (!/^[a-f0-9]{64}$/.test(id)) throw Error('invalid container');
    return {
      id,
      name: required(c.name, 255),
      state: text(c.state, 32),
      runtimeLabel: text(c.runtimeLabel, 255) ?? undefined,
      composeProject: text(c.composeProject, 255) ?? undefined,
      composeService: text(c.composeService, 255) ?? undefined,
      hints: text(c.hints, 2048),
      mounts:
        c.mounts === null
          ? null
          : rows(c.mounts, 2048, (m) => {
              if (m.rw !== null && typeof m.rw !== 'boolean') throw Error('invalid mode');
              return {
                type: text(m.type, 64),
                name: text(m.name, 255),
                source: text(m.source, 4096),
                target: text(m.target, 4096),
                rw: m.rw,
              };
            }),
    };
  });
  return {
    engine: required(data.engine, 256),
    notes: [...new Set<string>(data.notes)],
    containers,
    volumes: rows(data.volumes, 256, (v) => ({
      name: required(v.name, 255),
      scope: text(v.scope, 255),
      driver: text(v.driver, 255),
      mountpoint: text(v.mountpoint, 4096),
    })),
  };
}
