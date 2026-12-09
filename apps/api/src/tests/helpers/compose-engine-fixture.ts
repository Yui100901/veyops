import { randomBytes } from 'node:crypto';
import { Readable } from 'node:stream';
import { posix } from 'node:path';
import { EngineError, readBytes } from '../../infrastructure/docker/engine';

export const fixtureCompose = 'services:\n  web:\n    image: ${VEYOPS_IMAGE}\n';
export async function fixtureSftp(
  _target: unknown,
  _options: unknown,
  run: (fs: unknown) => Promise<unknown>,
) {
  const file = Buffer.from('FROM scratch\n');
  const stat = (path: string, cb: (error: unknown, stat?: object) => void) => {
    if (path.endsWith('.dockerignore')) return cb(Object.assign(Error('missing'), { code: 2 }));
    cb(null, {
      size: file.length,
      mode: 0o644,
      isFile: () => true,
      isDirectory: () => false,
      isSymbolicLink: () => false,
    });
  };
  return run({
    realpath: (p: string, cb: (e: null, p: string) => void) => cb(null, p),
    lstat: stat,
    readlink: (p: string, cb: (e: null, p: string) => void) => cb(null, p),
    readdir: (_p: string, cb: (e: null, list: object[]) => void) =>
      cb(null, [{ filename: 'Dockerfile' }]),
    createReadStream: (p: string) =>
      Readable.from([posix.basename(p) === 'Dockerfile' ? file : Buffer.alloc(0)]),
  });
}
const reply = (obj: unknown) => Readable.from([Buffer.from(JSON.stringify(obj) + '\n')]);
export function composeEngineFixture(imageId: string) {
  type Item = {
    Id: string;
    Name: string;
    Image: string;
    Config: { Image: string; Labels: Record<string, string> };
    State: { Running: boolean; Status: string; ExitCode: number };
  };
  const containers = new Map<string, Item>(),
    resources = new Map<string, object>();
  return {
    read(path: string) {
      const url = new URL('http://fixture' + path);
      if (url.pathname === '/containers/json') {
        const f = JSON.parse(url.searchParams.get('filters') || '{}');
        return [...containers.values()]
          .filter(
            (c) =>
              (!f.status || f.status.includes(c.State.Status)) &&
              (f.label ?? []).every((s: string) => {
                const [k, v] = s.split('=');
                return c.Config.Labels[k] === v;
              }),
          )
          .map(({ Id }) => ({ Id }));
      }
      if (url.pathname.startsWith('/containers/')) {
        const id = decodeURIComponent(url.pathname.split('/')[2]);
        const c = containers.get(id) ?? [...containers.values()].find((c) => c.Name === '/' + id);
        if (!c) throw new EngineError(404);
        return structuredClone(c);
      }
      if (/^\/(networks|volumes)\//.test(path)) {
        const r = resources.get(path);
        if (!r) throw new EngineError(404);
        return r;
      }
    },
    async stream(
      path: string,
      method: string,
      body?: Readable,
      onOperation?: (name: string) => void | Promise<void>,
    ) {
      const url = new URL('http://fixture' + path);
      const config = async () => JSON.parse((await readBytes(body!)).toString());
      if (url.pathname === '/build') {
        await readBytes(body!);
        await onOperation?.('build ' + url.searchParams.get('t'));
        return reply({ aux: { ID: imageId } });
      }
      if (url.pathname === '/images/create') {
        await onOperation?.('pull ' + url.searchParams.get('fromImage'));
        return reply({ status: 'ok' });
      }
      if (url.pathname === '/networks/create' || url.pathname === '/volumes/create') {
        const data = await config();
        resources.set(url.pathname.replace('create', data.Name), data);
        return reply(data);
      }
      if (url.pathname === '/containers/create') {
        const spec = await config(),
          Id = randomBytes(32).toString('hex');
        containers.set(Id, {
          Id,
          Name: '/' + url.searchParams.get('name'),
          Image: imageId,
          Config: spec,
          State: { Running: false, Status: 'created', ExitCode: 0 },
        });
        return reply({ Id });
      }
      if (url.pathname.startsWith('/containers/')) {
        const [, , id, op] = url.pathname.split('/'),
          c = containers.get(id);
        if (!c) throw new EngineError(404);
        if (op === 'rename') c.Name = '/' + url.searchParams.get('name');
        else if (op === 'start' || op === 'stop') {
          await onOperation?.(op + ' ' + c.Config.Image);
          c.State = {
            Status: op === 'start' ? 'running' : 'exited',
            Running: op === 'start',
            ExitCode: 0,
          };
        } else if (method === 'DELETE') containers.delete(id);
        else throw Error('Unexpected container operation');
        return reply({});
      }
    },
  };
}
