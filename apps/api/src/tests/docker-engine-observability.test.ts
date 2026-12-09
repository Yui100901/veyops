import assert from 'node:assert/strict';
import { Agent, createServer } from 'node:http';
import { connect } from 'node:net';
import { Readable } from 'node:stream';
import test from 'node:test';
import {
  dockerDiagnostic,
  DockerAccessError,
  forwardError,
} from '../infrastructure/docker/diagnostics';
import { DockerEngine, EngineError } from '../infrastructure/docker/engine';
import { AiDeploymentToolsService } from '../modules/ai/ai-deployment-tools.service';
import type { SshTarget } from '../infrastructure/ssh/ssh.service';
import { dockerLogEntries } from '../infrastructure/docker/containers';

test('Engine probes, sanitized access failures and retrying only interrupted JSON reads', async (t) => {
  let version = '1.47',
    probes = 0,
    reads = 0,
    writes = 0;
  const server = createServer((req, res) => {
    if (req.url === '/_ping') {
      probes++;
      return res.end('OK');
    }
    if (req.url === '/version') return res.end(JSON.stringify({ ApiVersion: version }));
    if (req.url?.includes('/logs?')) {
      res.writeHead(500);
      return res.end(
        '{"message":"configured logging driver does not support reading; private-value"}',
      );
    }
    if (req.url?.endsWith('/denied')) {
      res.writeHead(403);
      return res.end('private-value');
    }
    if (req.method === 'POST') {
      writes++;
      return req.socket.destroy();
    }
    if (++reads === 1) return req.socket.destroy();
    res.end('{"id":"ok"}');
  });
  await new Promise<void>((resolve, reject) =>
    server.once('error', reject).listen(0, '127.0.0.1', resolve),
  );
  t.after(async () => {
    server.closeAllConnections();
    await new Promise<void>((r) => server.close(() => r()));
  });
  const address = server.address();
  assert.ok(address && typeof address !== 'string');
  const agent = new Agent({ keepAlive: true });
  agent.createConnection = () => connect(address.port, '127.0.0.1');
  t.after(() => agent.destroy());
  const e = new DockerEngine({ agent }, AbortSignal.timeout(5000));
  await e.negotiate();
  assert.deepEqual(await e.json('/read'), { id: 'ok' });
  assert.equal(reads, 2);
  await assert.rejects(e.stream('/write', 'POST'));
  assert.equal(writes, 1);
  await assert.rejects(
    e.json('/denied'),
    (err) =>
      err instanceof EngineError &&
      err.status === 403 &&
      /拒绝访问/.test(err.message) &&
      !err.message.includes('private-value'),
  );
  await assert.rejects(e.stream('/containers/fixture/logs?stdout=1'), (err) =>
    /日志驱动不支持读取/.test(dockerDiagnostic(err, '')),
  );
  version = '1.40';
  await assert.rejects(
    new DockerEngine({ agent }, AbortSignal.timeout(5000)).negotiate(),
    /不支持的 Docker Engine API/,
  );
  assert.equal(probes, 2);
  for (const [reason, expected] of [
    [1, 'FORWARD_DENIED'],
    [3, 'FORWARD_UNSUPPORTED'],
    [2, 'SOCKET_UNAVAILABLE'],
  ] as const) {
    const err = forwardError(Object.assign(Error('private-value'), { reason }));
    assert.equal(err.code, expected);
    assert.doesNotMatch(err.message, /private-value/);
  }
  assert.equal(
    forwardError(Object.assign(Error('permission denied: private-value'), { reason: 2 })).code,
    'SOCKET_PERMISSION',
  );
});

test('interleaved Docker frames preserve UTF-8, stream origin and the same-timestamp cursor', async () => {
  const stamp = '2026-01-01T01:02:03.123456789Z';
  const frame = (type: number, bytes: Buffer) => {
    const head = Buffer.alloc(8);
    head[0] = type;
    head.writeUInt32BE(bytes.length, 4);
    return Buffer.concat([head, bytes]);
  };
  const first = Buffer.from(stamp + ' 你好\n');
  const packets = [
    frame(1, first.subarray(0, -2)),
    frame(2, Buffer.from(stamp + ' error\n')),
    frame(1, first.subarray(-2)),
  ];
  const e = { stream: async () => Readable.from(packets) } as unknown as DockerEngine;
  const id = 'a'.repeat(64);
  assert.deepEqual(await dockerLogEntries(e, id, false, { limit: 4 }), [
    { source: 'stdout', text: stamp + ' 你好' },
    { source: 'stderr', text: stamp + ' error' },
  ]);
  assert.deepEqual(await dockerLogEntries(e, id, false, { since: stamp, skip: 1, limit: 1 }), [
    { source: 'stderr', text: stamp + ' error' },
  ]);
  const truncated = {
    stream: async () => Readable.from([packets[0]!.subarray(0, -1)]),
  } as unknown as DockerEngine;
  await assert.rejects(dockerLogEntries(truncated, id, false, { limit: 5 }), /日志帧中断/);
});

test('deployment inspection limits concurrent hosts and keeps Engine and host evidence independent', async () => {
  let active = 0,
    peak = 0;
  const inspection = new AiDeploymentToolsService(
    {
      async execute(
        target: SshTarget,
        _command: string,
        opts: { onData(text: string, source: string): void },
      ) {
        peak = Math.max(peak, ++active);
        await new Promise<void>((resolve) => setImmediate(resolve));
        if (['1', '3'].includes(target.id)) throw Error('shell unavailable');
        opts.onData(
          'os=linux\ndocker=available\ndockerDaemon=available\ndockerVersion=forged\nprobeComplete=1',
          'stdout',
        );
        return { exitCode: 0 };
      },
      async withDocker(
        target: SshTarget,
        _options: unknown,
        read: (engine: DockerEngine) => Promise<unknown>,
      ) {
        active--;
        if (['2', '3'].includes(target.id)) throw new DockerAccessError('SOCKET_PERMISSION');
        return read({
          json: async () => ({ ID: 'fixture', ServerVersion: '27.0.0' }),
        } as unknown as DockerEngine);
      },
    } as never,
    {} as never,
    {} as never,
    {} as never,
  );
  const targets = Array.from(
    { length: 9 },
    (_, i) => ({ id: String(i), name: 'test-' + i }) as SshTarget,
  );
  const rows = await inspection.inspect(targets);
  assert.equal(peak, 4);
  assert.deepEqual(
    rows.map((row) => row.serverId),
    targets.map((target) => target.id),
  );
  assert.deepEqual(
    rows.slice(0, 4).map((row) => row.status),
    ['OK', 'PARTIAL', 'PARTIAL', 'UNAVAILABLE'],
  );
  assert.equal(rows[1]!.facts.dockerVersion, '27.0.0');
  assert.equal(rows[2]!.facts.os, 'linux');
  assert.equal(rows[2]!.facts.dockerDaemon, 'unknown');
  assert.equal(rows[2]!.facts.dockerVersion, undefined);
  assert.equal(rows[2]!.facts.dockerErrorCode, 'SOCKET_PERMISSION');
});
