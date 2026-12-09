import assert from 'node:assert/strict';
import test from 'node:test';
import { createServer } from 'node:http';
import { createConnection } from 'node:net';
import { createHash } from 'node:crypto';
import { Server, utils } from 'ssh2';
import { SshService } from '../infrastructure/ssh/ssh.service';
import { EngineError, withLocalEngine } from '../infrastructure/docker/engine';
import { dockerLogs } from '../infrastructure/docker/containers';

test('Engine HTTP negotiates a supported version over SSH streamlocal, validates the host and decodes framed logs', async (t) => {
  const id = 'f'.repeat(64);
  const daemon = createServer((req, res) => {
    if (req.url === '/version')
      return res.end(JSON.stringify({ ApiVersion: '1.48', MinAPIVersion: '1.41' }));
    if (req.url === '/v1.47/info') return res.end(JSON.stringify({ ID: 'fixture' }));
    if (req.url?.startsWith('/v1.47/containers/' + id + '/logs?')) {
      for (const [index, line] of ['stdout\n', 'stderr\n'].entries()) {
        const frame = Buffer.alloc(8);
        frame[0] = index + 1;
        frame.writeUInt32BE(Buffer.byteLength(line), 4);
        res.write(frame.subarray(0, 3));
        res.write(frame.subarray(3));
        res.write(line);
      }
      return res.end();
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise<void>((r, j) => daemon.once('error', j).listen(0, '127.0.0.1', r));
  const port = (daemon.address() as import('node:net').AddressInfo).port;
  const key = utils.generateKeyPairSync('ed25519');
  const hostKey = Buffer.from(key.public.split(' ')[1]!, 'base64');
  const sshd = new Server({ hostKeys: [key.private] }, (client) => {
    client.on('error', () => {});
    client.on('authentication', (ctx) =>
      ctx.method === 'password' && ctx.password === 'fixture' ? ctx.accept() : ctx.reject(),
    );
    client.on('openssh.streamlocal', (accept, reject, info) => {
      if (info.socketPath !== '/run/user/1000/docker.sock') return reject();
      const stream = accept();
      const peer = createConnection({ host: '127.0.0.1', port });
      peer.on('error', () => stream.destroy());
      stream.on('error', () => peer.destroy());
      stream.on('close', () => peer.destroy());
      peer.pipe(stream).pipe(peer);
    });
  });
  await new Promise<void>((r) => sshd.listen(0, '127.0.0.1', r));
  t.after(async () => {
    sshd.close();
    daemon.closeAllConnections();
    daemon.close();
  });
  const service = new SshService({ decrypt: async () => ({ password: 'fixture' }) } as never);
  const target = {
    id: 'test',
    name: 'test',
    host: '127.0.0.1',
    port: (sshd.address() as import('node:net').AddressInfo).port,
    username: 'user',
    credentialId: 'test',
    hostKeyFingerprint: createHash('sha256').update(hostKey).digest('hex'),
    dockerSocketPath: '/run/user/1000/docker.sock',
  };
  assert.deepEqual(
    await service.withDocker(target, { timeout: 5 }, (e) => dockerLogs(e, id, false, { limit: 2 })),
    ['stdout', 'stderr'],
  );
  await assert.rejects(
    service.withDocker({ ...target, hostKeyFingerprint: 'wrong' }, { timeout: 2 }, (e) =>
      e.json('/info'),
    ),
    /指纹/,
  );
  await assert.rejects(
    service.withDocker(target, { timeout: 2 }, (e) => e.json('/missing')),
    (err: unknown) => err instanceof EngineError && err.status === 404,
  );
});
test(
  'live local Engine returns daemon identity and image inventory',
  { skip: !process.env.TEST_DOCKER_SOCKET },
  async () => {
    await withLocalEngine(
      process.env.TEST_DOCKER_SOCKET!,
      AbortSignal.timeout(10000),
      async (engine) => {
        assert.ok((await engine.json<{ ID: string }>('/info')).ID);
        assert.ok(Array.isArray(await engine.json('/images/json?all=1')));
      },
    );
  },
);
