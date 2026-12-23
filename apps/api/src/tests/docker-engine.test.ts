import assert from 'node:assert/strict';
import test from 'node:test';
import { createServer } from 'node:http';
import { createConnection } from 'node:net';
import { createHash, randomUUID } from 'node:crypto';
import { Server, utils } from 'ssh2';
import { SshService } from '../infrastructure/ssh/ssh.service';
import { Readable } from 'node:stream';
import { imageProgress, inspectImage, registryAuthHeader } from '../infrastructure/docker/images';
import { EngineError, withLocalEngine, readBytes } from '../infrastructure/docker/engine';
import { dockerLogs, dockerLogEntries, containerPath } from '../infrastructure/docker/containers';

test('Docker registry headers keep URL-safe Base64 padding for every payload length', () => {
  const address = '127.0.0.1:5111';
  const lengths = new Set<number>();
  for (const password of ['x'.repeat(47), 'x'.repeat(48), 'x'.repeat(49), '测试🔑?>']) {
    const credentials = { username: 'runner', password };
    const header = registryAuthHeader(address, credentials);
    assert.equal(header.length % 4, 0);
    assert.match(header, /^[a-zA-Z0-9_-]+={0,2}$/);
    lengths.add(header.length - header.replace(/=+$/, '').length);
    assert.deepEqual(JSON.parse(Buffer.from(header, 'base64url').toString()), {
      ...credentials,
      serveraddress: address,
    });
  }
  assert.equal(lengths.size, 3);
  assert.equal(registryAuthHeader(''), 'e30=');
});

test('Engine HTTP negotiates a supported version over SSH streamlocal, validates the host and decodes framed logs', async (t) => {
  const id = 'f'.repeat(64);
  const daemon = createServer((req, res) => {
    if (req.url === '/_ping') return res.end('OK');
    if (req.url === '/version')
      return res.end(JSON.stringify({ ApiVersion: '1.48', MinAPIVersion: '1.41' }));
    if (req.url === '/v1.47/close-fixture') {
      res.setHeader('Connection', 'close');
      return res.end('{}');
    }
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
    client.on('session', (acceptSession) => {
      const session = acceptSession();
      session.on('exec', (accept, reject, request) => {
        if (request.command !== 'lock-fixture') return reject();
        const stream = accept();
        stream.write('fixt');
        stream.write('ure-ready\n');
        stream.once('data', (data: Buffer) => {
          stream.exit(data.toString() === 'release\n' ? 0 : 1);
          stream.end();
        });
      });
    });
    client.on('openssh.streamlocal', (accept, reject, info) => {
      const live =
        process.env.TEST_DOCKER_SOCKET && info.socketPath === process.env.TEST_DOCKER_SOCKET;
      if (!live && info.socketPath !== '/run/user/98765/docker.sock') return reject();
      const stream = accept();
      const peer = live
        ? createConnection({ path: info.socketPath })
        : createConnection({ host: '127.0.0.1', port });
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
    dockerSocketPath: '/run/user/98765/docker.sock',
  };
  assert.deepEqual(
    await service.withDocker(target, { timeout: 5 }, (e) => dockerLogs(e, id, false, { limit: 2 })),
    ['stdout', 'stderr'],
  );
  await service.withDocker(target, { timeout: 5, singleConnection: true }, async (engine) => {
    assert.deepEqual(await engine.json('/info'), { ID: 'fixture' });
    assert.equal(await inspectImage(engine, 'missing:tag'), undefined);
    assert.deepEqual(await engine.json('/info'), { ID: 'fixture' });
    await engine.json('/close-fixture');
    await assert.rejects(engine.json('/info'), /Docker 连接中断/);
  });
  const observed: string[] = [];
  let acquired!: () => void;
  const ready = new Promise<void>((r) => {
    acquired = r;
  });
  const held = await service.execute(target, 'lock-fixture', {
    timeout: 5,
    secrets: ['fixture'],
    handshake: { line: 'fixture-ready', onReady: acquired },
    onData: (text) => observed.push(text),
    interactiveInput: async (write) => {
      await ready;
      await write('release\n');
    },
  });
  assert.equal(held.exitCode, 0);
  assert.doesNotMatch(observed.join(''), /fixture/);
  if (process.env.TEST_DOCKER_SOCKET) {
    const liveTarget = { ...target, dockerSocketPath: process.env.TEST_DOCKER_SOCKET };
    const throughSsh = await service.withDocker(liveTarget, { timeout: 10 }, (engine) =>
      engine.json<{ ID: string }>('/info'),
    );
    await service.withDocker(liveTarget, { timeout: 30 }, async (e) => {
      // The fixture SSH server refuses shell commands other than the lock handshake.
      const { resourceReport } = await import('../modules/images/docker-resource-report.js');
      const report = await resourceReport(e);
      assert.equal(report.engineId, throughSsh.ID);
      assert.ok(Array.isArray(report.containers));
      assert.ok(Array.isArray(await e.json('/images/json?all=1')));
    });
    const local = await withLocalEngine(
      liveTarget.dockerSocketPath,
      AbortSignal.timeout(10_000),
      (engine) => engine.json<{ ID: string }>('/info'),
    );
    assert.ok(throughSsh.ID);
    assert.equal(throughSsh.ID, local.ID);
  }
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
        const info = await engine.json<{ ID: string; SecurityOptions?: string[] }>('/info');
        assert.ok(info.ID);
        if (process.env.TEST_DOCKER_ROOTLESS)
          assert.ok(info.SecurityOptions?.includes('name=rootless'));
        assert.ok(Array.isArray(await engine.json('/images/json?all=1')));
      },
    );
  },
);

test('Docker session limits isolate hosts and release cancelled waiters', async () => {
  const { DockerSessionLimits } = await import('../infrastructure/docker/session-limits.js');
  const slots = new DockerSessionLimits(2, 1);
  const signal = new AbortController().signal;
  const abort = new AbortController();
  const calls: string[] = [];
  let release!: () => void;
  const block = new Promise<void>((r) => {
    release = r;
  });
  const first = slots.run('a', signal, async () => {
    calls.push('a1');
    await block;
  });
  const pending = slots.run('a', abort.signal, async () => {
    calls.push('cancelled');
  });
  const second = slots.run('a', signal, async () => {
    calls.push('a2');
  });
  await slots.run('b', signal, async () => {
    calls.push('b');
  });
  abort.abort();
  await assert.rejects(pending);
  assert.deepEqual(calls, ['a1', 'b']);
  release();
  await Promise.all([first, second]);
  assert.deepEqual(calls, ['a1', 'b', 'a2']);
});

test(
  'live isolated Engine runs a fixture and reads raw and multiplexed logs',
  { skip: !process.env.TEST_DOCKER_SOCKET || !process.env.TEST_DOCKER_IMAGE },
  async () => {
    const image = process.env.TEST_DOCKER_IMAGE!;
    const signal = AbortSignal.timeout(120_000);
    await withLocalEngine(process.env.TEST_DOCKER_SOCKET!, signal, async (engine) => {
      await imageProgress(
        engine,
        '/images/create?' + new URLSearchParams({ fromImage: image }),
        registryAuthHeader(''),
      );
      const pinned = await inspectImage(engine, image);
      assert.ok(pinned?.Id);
      const name = 'veyops-logs-' + randomUUID();
      let previous = '';
      for (const [tty, driver] of [
        [false, 'json-file'],
        [true, 'json-file'],
        [false, 'none'],
      ] as const) {
        const config = {
          Image: pinned.Id,
          Tty: tty,
          Cmd: ['sh', '-c', 'echo stdout; echo stderr >&2'],
          Labels: { 'io.veyops.test': 'engine-smoke' },
          HostConfig: {
            LogConfig: { Type: driver },
            NetworkMode: 'none',
            ReadonlyRootfs: true,
            CapDrop: ['ALL'],
            SecurityOpt: ['no-new-privileges'],
          },
        };
        const response = await engine.stream(
          '/containers/create?name=' + name,
          'POST',
          Readable.from([JSON.stringify(config)]),
          { 'Content-Type': 'application/json' },
        );
        const path = containerPath(JSON.parse((await readBytes(response)).toString('utf8')).Id);
        try {
          if (previous) {
            assert.notEqual(path, previous);
            await assert.rejects(
              engine.stream(previous + '/restart', 'POST'),
              (e) => e instanceof EngineError && e.status === 404,
            );
          }
          previous = path;
          await readBytes(await engine.stream(path + '/start', 'POST'));
          const wait = await engine.stream(path + '/wait?condition=not-running', 'POST');
          assert.equal(JSON.parse((await readBytes(wait)).toString('utf8')).StatusCode, 0);
          if (driver === 'none') {
            const inspect = await engine.json<{ HostConfig: { LogConfig: { Type: string } } }>(
              path + '/json',
            );
            await assert.rejects(
              dockerLogEntries(engine, path.slice('/containers/'.length), tty, {
                limit: 8,
                driver: inspect.HostConfig.LogConfig.Type,
              }),
              /日志驱动不支持读取/,
            );
            continue;
          }
          const logs = await dockerLogEntries(engine, path.slice('/containers/'.length), tty, {
            limit: 8,
          });
          const lines = logs.map(({ text, source }) => [
            text.slice(text.indexOf(' ') + 1).trim(),
            source,
          ]);
          assert.ok(
            lines.some(
              ([text, source]) => text === 'stdout' && source === (tty ? 'combined' : 'stdout'),
            ),
          );
          assert.ok(
            lines.some(
              ([text, source]) => text === 'stderr' && source === (tty ? 'combined' : 'stderr'),
            ),
          );
        } finally {
          await withLocalEngine(
            process.env.TEST_DOCKER_SOCKET!,
            AbortSignal.timeout(15000),
            async (cleanup) => {
              await readBytes(await cleanup.stream(path + '?force=1&v=1', 'DELETE'));
            },
          );
        }
      }
    });
  },
);

test('isolated runner preserves resource limits, redacts fragmented output, and removes its own container', async () => {
  const { runBuildContainer } = await import('../infrastructure/docker/build-container.js');
  const requests: string[] = [];
  const full = 'c'.repeat(64),
    image = 'sha256:' + 'f'.repeat(64);
  const frame = (source: number, message: string) => {
    const header = Buffer.alloc(8);
    header[0] = source;
    header.writeUInt32BE(Buffer.byteLength(message), 4);
    return Buffer.concat([header, Buffer.from(message)]);
  };
  let fail = false;
  const connect: typeof withLocalEngine = async (socket, _signal, work) => {
    assert.equal(socket, '/run/user/1001/docker.sock');
    return work({
      json: async () => ({ Id: image }),
      stream: async (path: string, method: string, body?: Readable) => {
        requests.push(method + ' ' + path);
        if (path.startsWith('/containers/create?')) {
          const config = JSON.parse((await readBytes(body!)).toString());
          assert.equal(config.User, '0:0');
          assert.equal(config.Image, image);
          assert.deepEqual(config.HostConfig.CapDrop, ['ALL']);
          assert.deepEqual(config.HostConfig.SecurityOpt, ['no-new-privileges']);
          assert.equal(config.HostConfig.Memory, 1024 ** 3);
          assert.equal(config.HostConfig.NanoCpus, 2e9);
          assert.equal(config.HostConfig.PidsLimit, 128);
          assert.equal(config.HostConfig.ReadonlyRootfs, true);
          assert.deepEqual(
            config.HostConfig.Mounts.map((m: { Source: string; ReadOnly: boolean }) => [
              m.Source,
              m.ReadOnly,
            ]),
            [
              ['/tmp/work', false],
              ['/tmp/secret', true],
            ],
          );
          return Readable.from([JSON.stringify({ Id: full })]);
        }
        if (path.includes('/logs?'))
          return Readable.from([frame(1, 'hello secret'), frame(2, 'warn'), frame(1, 'value!')]);
        if (path.includes('/wait?')) return Readable.from(['{"StatusCode":13}']);
        if (fail && path.endsWith('/start')) throw Error('start failure');
        return Readable.from([]);
      },
    } as unknown as import('../infrastructure/docker/engine').DockerEngine);
  };
  const job = {
    taskId: 'fixture',
    image: 'example:latest',
    script: 'echo ok',
    workspace: '/tmp/work',
    env: ['A=1'],
    secretDirectory: '/tmp/secret',
    isolatedSocket: '/run/user/1001/docker.sock',
  };
  const options = {
    signal: new AbortController().signal,
    timeout: 10,
    secrets: ['secretvalue'],
    onData: () => {},
  };
  assert.deepEqual(await runBuildContainer(job, options, connect), {
    exitCode: 13,
    stdout: 'hello [REDACTED]!',
    stderr: 'warn',
  });
  assert.equal(requests.at(-1), 'DELETE /containers/' + full + '?force=1&v=1');
  fail = true;
  await assert.rejects(runBuildContainer(job, options, connect), /start failure/);
  assert.equal(requests.at(-1), 'DELETE /containers/' + full + '?force=1&v=1');
});

test('Compose health accepts successful jobs and ignores orphans, but rejects an unhealthy service and a changed daemon', async () => {
  const { composeHealthCheck } = await import('../modules/pipelines/release-health.js');
  const names = ['web', 'init', 'retired', 'web'];
  let unhealthy = false;
  const engine = {
    json: async (path: string) => {
      if (path === '/info') return { ID: 'one' };
      if (path.startsWith('/containers/json?'))
        return names.map((_, i) => ({ Id: String(i + 1).repeat(64) }));
      const id = path.split('/')[2]!;
      const i = Number(id[0]) - 1;
      return {
        Id: id,
        Config: {
          Labels: {
            'com.docker.compose.project': 'demo',
            'com.docker.compose.service': names[i],
            'com.docker.compose.oneoff': i === 3 ? 'True' : 'False',
          },
        },
        State:
          i === 0
            ? {
                Status: 'running',
                ExitCode: 0,
                Health: { Status: unhealthy ? 'unhealthy' : 'healthy' },
              }
            : { Status: 'exited', ExitCode: i === 1 ? 0 : 1 },
      };
    },
  } as unknown as import('../infrastructure/docker/engine').DockerEngine;
  await composeHealthCheck(engine, 'demo', ['web', 'init'], 'one');
  await assert.rejects(composeHealthCheck(engine, 'demo', ['web'], 'two'), /引擎已变化/);
  unhealthy = true;
  await assert.rejects(composeHealthCheck(engine, 'demo', ['web'], 'one'), /健康检查失败/);
});

test(
  'live manager runner delivers separated output and cleans up a finished build',
  { skip: !process.env.TEST_DOCKER_SOCKET || !process.env.TEST_DOCKER_IMAGE },
  async () => {
    const { runBuildContainer } = await import('../infrastructure/docker/build-container.js');
    const { mkdtemp, rm } = await import('node:fs/promises');
    const { tmpdir } = await import('node:os');
    const { join } = await import('node:path');
    const workspace = await mkdtemp(join(tmpdir(), 'veyops-engine-smoke-'));
    try {
      const result = await runBuildContainer(
        {
          taskId: 'smoke',
          isolatedSocket: process.env.TEST_DOCKER_ROOTLESS
            ? process.env.TEST_DOCKER_SOCKET
            : undefined,
          workspace,
          image: process.env.TEST_DOCKER_IMAGE!,
          env: [],
          script: 'echo clean; echo secret >&2',
        },
        {
          signal: new AbortController().signal,
          timeout: 60,
          secrets: ['secret'],
          onData: () => {},
        },
        (_socket, signal, run) => withLocalEngine(process.env.TEST_DOCKER_SOCKET!, signal, run),
      );
      assert.deepEqual(result, { exitCode: 0, stdout: 'clean\n', stderr: '[REDACTED]\n' });
    } finally {
      await rm(workspace, { recursive: true, force: true });
    }
  },
);

test(
  'two-daemon restoration assigns the destination tag only after checking the original immutable ID',
  {
    skip:
      !process.env.TEST_DOCKER_SOURCE_SOCKET ||
      !process.env.TEST_DOCKER_SOCKET ||
      !process.env.TEST_DOCKER_IMAGE,
  },
  async () => {
    const { mkdtemp, rm, readFile } = await import('node:fs/promises');
    const { tmpdir } = await import('node:os');
    const { join } = await import('node:path');
    const { createReadStream, createWriteStream } = await import('node:fs');
    const { randomUUID } = await import('node:crypto');
    const { restorePinnedImage } = await import('../infrastructure/docker/restore-image.js');
    const { saveImageArchive, tagImage, removeImage } =
      await import('../infrastructure/docker/images.js');
    const source = process.env.TEST_DOCKER_SOURCE_SOCKET!,
      target = process.env.TEST_DOCKER_SOCKET!,
      original = process.env.TEST_DOCKER_IMAGE!;
    const signal = AbortSignal.timeout(90000);
    const tag = 'veyops-ci-' + randomUUID() + ':transfer';
    const stage = await mkdtemp(join(tmpdir(), 'veyops-engine-transfer-'));
    const file = join(stage, 'image.tar.gz');
    try {
      const src = await withLocalEngine(source, signal, (engine) =>
        engine.json<{ ID: string }>('/info'),
      );
      const dest = await withLocalEngine(target, signal, (engine) =>
        engine.json<{ ID: string }>('/info'),
      );
      assert.ok(src.ID && dest.ID && src.ID !== dest.ID);
      const { id, receipt } = await withLocalEngine(source, signal, async (engine) => {
        const image = await inspectImage(engine, original);
        assert.ok(image?.Id);
        await tagImage(engine, image.Id, tag);
        return {
          id: image.Id,
          receipt: await saveImageArchive(
            engine,
            image.Id,
            () => createWriteStream(file, { flags: 'wx', mode: 0o600 }),
            32 * 1024 ** 2,
          ),
        };
      });
      const bytes = await readFile(file);
      assert.equal(bytes.length, receipt.sizeBytes);
      assert.equal(createHash('sha256').update(bytes).digest('hex'), receipt.checksum);
      await withLocalEngine(target, signal, async (engine) => {
        assert.equal(await inspectImage(engine, tag), undefined);
        if (process.env.TEST_DOCKER_CLASSIC_PAIR) {
          assert.equal(await inspectImage(engine, id), undefined);
          await restorePinnedImage(engine, createReadStream(file), tag, id);
          assert.equal((await inspectImage(engine, tag))?.Id, id);
        } else {
          try {
            await restorePinnedImage(engine, createReadStream(file), tag, id);
            assert.equal((await inspectImage(engine, tag))?.Id, id);
          } catch (error) {
            assert.match(String(error), /目标 Docker 无法确认原始镜像 ID 或平台/);
            assert.equal(await inspectImage(engine, id), undefined);
            assert.equal(await inspectImage(engine, tag), undefined);
          }
        }
      });
      assert.equal(
        (await withLocalEngine(source, signal, (engine) => inspectImage(engine, tag)))?.Id,
        id,
      );
    } finally {
      await rm(stage, { recursive: true, force: true });
      await Promise.all(
        [source, target].map((socket) =>
          withLocalEngine(socket, AbortSignal.timeout(10000), async (engine) => {
            if (await inspectImage(engine, tag)) await removeImage(engine, tag);
          }),
        ),
      );
    }
  },
);

test('registry login scopes the client configuration to the authenticated registry and supports identity tokens', async () => {
  const { registryClientConfig } = await import('../infrastructure/docker/images.js');
  const { DockerEngine } = await import('../infrastructure/docker/engine.js');
  const engine = new DockerEngine({}, AbortSignal.timeout(1000));
  const credentials = { username: 'user', password: 'private-test-value' };
  let token = '';
  let address = 'registry.internal:5000';
  engine.stream = async (path, method, body) => {
    assert.equal(path, '/auth');
    assert.equal(method, 'POST');
    assert.deepEqual(JSON.parse((await readBytes(body!)).toString()), {
      ...credentials,
      serveraddress: address,
    });
    return Readable.from([
      JSON.stringify({ Status: 'Login Succeeded', IdentityToken: token }),
    ]) as import('node:http').IncomingMessage;
  };
  assert.deepEqual(JSON.parse(await registryClientConfig(engine, address, credentials)), {
    auths: { [address]: { auth: Buffer.from('user:private-test-value').toString('base64') } },
  });
  address = 'docker.io';
  token = 'test-identity-token';
  assert.deepEqual(JSON.parse(await registryClientConfig(engine, address, credentials)), {
    auths: { 'https://index.docker.io/v1/': { identitytoken: token } },
  });
});

test(
  'a live private registry rejects invalid auth and returns a pullable digest for an authenticated push',
  {
    skip:
      !process.env.TEST_DOCKER_REGISTRY ||
      !process.env.TEST_DOCKER_SOCKET ||
      !process.env.TEST_DOCKER_IMAGE,
  },
  async () => {
    const { tagImage, removeImage, pushImage, verifyPushedTag, registryClientConfig } =
      await import('../infrastructure/docker/images.js');
    const address = process.env.TEST_DOCKER_REGISTRY!;
    assert.match(address, /^127\.0\.0\.1:\d{1,5}$/);
    const repository = address + '/veyops/fixture';
    const ref = repository + ':smoke';
    const credentials = {
      username: 'runner',
      password: process.env.TEST_DOCKER_REGISTRY_PASSWORD!,
    };
    assert.ok(credentials.password);
    await withLocalEngine(
      process.env.TEST_DOCKER_SOCKET!,
      AbortSignal.timeout(90000),
      async (engine) => {
        const source = await inspectImage(engine, process.env.TEST_DOCKER_IMAGE!);
        assert.ok(source?.Id);
        assert.equal(await inspectImage(engine, ref), undefined);
        const auth = registryAuthHeader(address, credentials);
        await registryClientConfig(engine, address, credentials);
        await tagImage(engine, source.Id, ref);
        try {
          const wrong = registryAuthHeader(address, {
            username: credentials.username,
            password: 'wrong-password',
          });
          await assert.rejects(pushImage(engine, repository, 'smoke', wrong));
          const digest = await pushImage(engine, repository, 'smoke', auth);
          await verifyPushedTag(engine, ref, digest, auth);
          await removeImage(engine, ref);
          const immutable = repository + '@' + digest;
          await imageProgress(
            engine,
            '/images/create?' + new URLSearchParams({ fromImage: immutable }),
            auth,
          );
          assert.equal((await inspectImage(engine, immutable))?.Id, source.Id);
        } finally {
          if (await inspectImage(engine, ref)) await removeImage(engine, ref);
        }
      },
    );
  },
);
