import { resourceReport, DockerResourceReports } from '../modules/images/docker-resource-report';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import test from 'node:test';
import { load } from 'js-yaml';
import {
  containerConfig,
  exportConfigs,
  readContainerConfig,
} from '../modules/service-logs/container-config';
import { createContainer, createSpec } from '../modules/images/container-create';
import { imageDetail } from '../modules/images/image-detail';
import { withLocalEngine, readBytes } from '../infrastructure/docker/engine';
import { inspectImage, imageProgress } from '../infrastructure/docker/images';

test('reverse output masks freeform secrets, preserves port bindings and shares volume names across services', () => {
  const raw = {
    Id: '1'.repeat(64),
    Name: '/web',
    Image: 'sha256:' + 'a'.repeat(64),
    Config: {
      Image: 'test:fixture',
      Env: ['EMPTY=', 'TOKEN=not-for-export'],
      Cmd: ['sh', '-c', 'echo not-for-export'],
      Labels: { key: 'not-for-export' },
    },
    HostConfig: {
      PortBindings: {
        '80/tcp': [
          { HostIp: '::1', HostPort: '8080' },
          { HostIp: '127.0.0.1', HostPort: '8081' },
        ],
      },
    },
    Mounts: [
      {
        Type: 'volume',
        Name: 'data',
        Source: '/var/lib/docker/volumes/data',
        Destination: '/data',
        RW: false,
      },
      { Type: 'bind', Source: "/tmp/app's/$data", Destination: '/input', RW: false },
    ],
    NetworkSettings: {
      Networks: { front: { Aliases: ['web', 'api', '1'.repeat(12)] }, back: { Aliases: [] } },
    },
  };
  const config = containerConfig(raw);
  const output = exportConfigs([config, { ...config, name: 'worker' }]);
  assert.doesNotMatch(JSON.stringify([config, output]), /not-for-export/);
  const model = load(output.compose) as {
    services: {
      web: {
        environment: Record<string, string>;
        ports: unknown[];
        volumes: { type: string; source: string }[];
      };
    };
    volumes: Record<string, unknown>;
    networks: Record<string, unknown>;
  };
  assert.equal(model.services.web.environment.EMPTY, '');
  assert.equal(model.services.web.ports.length, 2);
  assert.equal(Object.keys(model.volumes).length, 1);
  assert.equal(Object.keys(model.networks).length, 2);
  assert.equal(
    model.services.web.volumes.find((v) => v.type === 'bind')?.source,
    "/tmp/app's/$$data",
  );
  assert.match(output.run, /\[::1\]:8080:80\/tcp/);
});
test('reverse keeps the effective command after an entrypoint override and preserves a second network on bridge', () => {
  const config = containerConfig(
    {
      Id: 'a'.repeat(64),
      Name: '/web',
      Image: 'sha256:' + 'b'.repeat(64),
      Config: { Image: 'demo', Entrypoint: ['sh', '-c'], Cmd: ['server'] },
      HostConfig: { NetworkMode: 'bridge' },
      NetworkSettings: { Networks: { bridge: {}, front: { Aliases: ['web-alias'] } } },
    },
    { Entrypoint: ['node'], Cmd: ['server'] },
  );
  const exported = load(exportConfigs([config]).compose) as {
    services: { web: { command: string[]; networks: Record<string, unknown> } };
  };
  assert.deepEqual(exported.services.web.command, ['server']);
  assert.equal(Object.keys(exported.services.web.networks).length, 2);
});

test('container creation validates named mounts, local ports and secrets before creating a task', () => {
  process.env.ENCRYPTION_KEY = randomBytes(32).toString('hex');
  const input = {
    name: 'worker',
    start: false,
    env: ['PASSWORD=never-persist-this'],
    ports: ['8080:80'],
    volumes: ['data:/data:ro'],
  };
  const spec = createSpec(input, 'host', 'id');
  assert.ok(!JSON.stringify(spec).includes('never-persist-this'));
  assert.equal(spec.bindings['80/tcp']![0]!.HostIp, '127.0.0.1');
  const exposed = createSpec(
    { ...input, ports: ['192.0.2.1:8080:80/tcp', '[::1]:8080:80/tcp'] },
    'host',
    'id',
  );
  assert.deepEqual(
    exposed.bindings['80/tcp']!.map((p) => p.HostIp),
    ['192.0.2.1', '::1'],
  );
  for (const options of [
    { ports: ['192.300.0.1:8080:80'] },
    { ports: ['0:123'] },
    { ports: ['8080:80', '8080:8000/tcp'] },
    { volumes: ['/host:/data'] },
    { volumes: ['data:/etc/../tmp'] },
    { env: ['A=1', 'A=2'] },
  ])
    assert.throws(() => createSpec({ ...input, ...options }, 'host', 'id'));
});
test(
  'live Engine creates a stopped container and reads its image usage and reverse configuration',
  { skip: !process.env.TEST_DOCKER_SOCKET || !process.env.TEST_DOCKER_IMAGE },
  async () => {
    process.env.ENCRYPTION_KEY = randomBytes(32).toString('hex');
    const name = 'veyops-phase2-' + randomUUID(),
      ref = process.env.TEST_DOCKER_IMAGE!;
    await withLocalEngine(
      process.env.TEST_DOCKER_SOCKET!,
      AbortSignal.timeout(120000),
      async (engine) => {
        if (!(await inspectImage(engine, ref)))
          await imageProgress(
            engine,
            '/images/create?' + new URLSearchParams({ fromImage: ref }),
            'e30',
          );
        const id = (await inspectImage(engine, ref))!.Id;
        const spec = createSpec(
          { name, start: false, env: ['PRIVATE=never-show-value'], ports: [], volumes: [] },
          'host',
          id,
        );
        let created = '';
        try {
          await createContainer(engine, spec, 'host', id, ref, name, (line) => {
            created = line.trim().split(' · ').at(-1)!;
          });
          assert.match(created, /^[0-9a-f]{64}$/);
          const result = await readContainerConfig(engine, created);
          assert.equal(result.name, name);
          assert.equal(result.imageId, id);
          assert.ok(!JSON.stringify(result).includes('never-show-value'));
          const detail = await imageDetail(engine, id);
          assert.equal(detail.containers.find((c) => c.id === created)?.state, 'created');
          assert.ok(detail.history.length > 0);
        } finally {
          if (created)
            await readBytes(
              await engine.stream('/containers/' + created + '?force=0&v=0', 'DELETE'),
            );
        }
      },
    );
  },
);

test('resource report preserves partial inventory, references and uncertainty without leaking inspect values', async () => {
  const replies: Record<string, unknown> = {
    '/info': { ID: 'fixture', ServerVersion: 'fixture-version' },
    '/system/df?type=volume': { Volumes: [] },
    '/containers/json?all=1&limit=501': [
      {
        Id: 'app',
        Names: ['/app'],
        Status: 'Up (healthy)',
        State: 'running',
        ImageID: 'image',
        Labels: { private: 'do-not-disclose' },
        Mounts: [
          { Type: 'bind', Source: '/do-not-disclose', Destination: '/app', RW: false },
          { Type: 'volume', Name: 'db', Destination: '/db', RW: true },
        ],
        Ports: [{ PrivatePort: 80, Type: 'tcp', IP: '127.0.0.1', PublicPort: 8080 }],
        NetworkSettings: { Networks: { front: { NetworkID: 'net', IPAddress: '192.0.2.1' } } },
      },
    ],
    '/volumes': { Volumes: [{ Name: 'db', Driver: 'local', Scope: 'local' }] },
    '/networks': [{ Id: 'net', Name: 'front', IPAM: { Config: [{ Subnet: '192.0.2.0/24' }] } }],
  };
  const engine = {
    json: async (path: string) => {
      if (!(path in replies)) throw Error('unavailable');
      return replies[path];
    },
  } as Parameters<typeof resourceReport>[0];
  const complete = await resourceReport(engine);
  assert.deepEqual(complete.errors, []);
  assert.deepEqual(complete.volumes[0]?.containers, ['app']);
  assert.equal(complete.volumes[0]?.bytes, null);
  assert.deepEqual(complete.volumes[0]?.consumers, [{ name: 'app', writable: true }]);
  assert.deepEqual(complete.networks[0]?.containers, ['app']);
  assert.equal(complete.containers[0]?.ports[0]?.host, 8080);
  assert.doesNotMatch(JSON.stringify(complete), /do-not-disclose/);
  replies['/system/df?type=volume'] = { Volumes: [{ Name: 'db', UsageData: { Size: 0 } }] };
  assert.equal((await resourceReport(engine)).volumes[0]?.bytes, 0);
  delete replies['/containers/json?all=1&limit=501'];
  const partial = await resourceReport(engine);
  assert.equal(partial.completeContainerList, false);
  assert.deepEqual(partial.errors, ['容器清单不可读']);
  assert.equal(partial.volumes[0]?.name, 'db');
});

test('resource diagnostics isolates unavailable hosts and shares a concurrent read on the same connection', async () => {
  let reads = 0;
  let credentialNonce = 'first',
    dockerSocketPath = '/var/run/docker.sock';
  const service = new DockerResourceReports(
    {
      sshTarget: async (id: string) => ({ id, name: id, credentialNonce, dockerSocketPath }),
    } as never,
    {
      withDocker: async (target: { id: string }) => {
        reads++;
        if (target.id === 'gone') throw Error('offline');
        return { engineId: target.id, errors: [] };
      },
    } as never,
  );
  const [both, again] = await Promise.all([
    service.collect(['up', 'gone']),
    service.collect(['up']),
  ]);
  assert.equal(reads, 2);
  assert.equal(both.servers.length, 2);
  assert.ok('error' in both.servers[1]!);
  assert.deepEqual(both.servers[0], again.servers[0]);
  credentialNonce = 'rotated';
  await service.collect(['up']);
  dockerSocketPath = '/run/user/1000/docker.sock';
  await service.collect(['up']);
  assert.equal(reads, 4);
});
