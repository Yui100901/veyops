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
  for (const options of [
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
