import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash, generateKeyPairSync, randomBytes, randomUUID } from 'node:crypto';
import { createWriteStream } from 'node:fs';
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { setTimeout as delay } from 'node:timers/promises';
import { pack } from 'tar-stream';
import { seal, unpack, rewrap, validateManifest } from '../modules/app-transfers/bundle';
import { treeReceipt } from '../infrastructure/docker/app-transfer/volume';
import { capturePlan } from '../infrastructure/docker/app-transfer/source';
import { captureApp } from '../infrastructure/docker/app-transfer/capture';
import {
  restorePlan,
  restoreApp,
  cleanupOwned,
  requireCleanRestore,
} from '../infrastructure/docker/app-transfer/restore';
import { summary, type Manifest } from '../infrastructure/docker/app-transfer/types';
import {
  DockerEngine,
  EngineError,
  withLocalEngine,
  readBytes,
} from '../infrastructure/docker/engine';
import { listContainers } from '../infrastructure/docker/containers';
import { DockerResources } from '../infrastructure/docker/resources';
import { inspectImage, removeImage } from '../infrastructure/docker/images';

const id = 'a'.repeat(64),
  img = 'sha256:' + id;
const secret = 'EXAMPLE_PASSWORD=archive-only-test';
const options = { prefix: '', start: false, empty: false, volumeMap: {}, bindMap: {} };
const signal = () => AbortSignal.timeout(30000);
const journal = async () => {};
function manifest(): Manifest {
  return {
    version: 1,
    engine: 'source',
    created: 0,
    containers: [
      {
        id,
        name: 'app',
        image: img,
        running: true,
        config: { Env: [secret], Labels: {} },
        ports: [],
        mounts: [],
        networks: [{ name: 'bridge', aliases: [] }],
        restart: { Name: 'no', MaximumRetryCount: 0 },
        readonlyRoot: false,
      },
    ],
    images: [{ id: img, platform: 'linux/amd64' }],
    networks: [{ name: 'bridge', driver: 'bridge', internal: false }],
    volumes: [],
  };
}
function archive(
  rows: { name: string; type?: string; text?: string; uid?: number; gid?: number; mode?: number }[],
) {
  const tar = pack();
  for (const row of rows) {
    const body = Buffer.from(row.text ?? '');
    const header = {
      name: row.name,
      type: row.type ?? 'file',
      size: body.length,
      uid: row.uid ?? 123,
      gid: row.gid ?? 456,
      mode: row.mode ?? 0o640,
    };
    tar.entry(header, body);
  }
  tar.finalize();
  return tar;
}
test('volume receipt verifies relative paths, content, numeric ownership and permissions independently of tar order', async () => {
  const a = { name: './dir', type: 'directory', mode: 0o750 },
    b = { name: './dir/value', text: 'known nonempty contents' };
  const r = await treeReceipt(archive([a, b]), signal());
  assert.deepEqual(
    { files: r.files, bytes: r.bytes, directories: r.directories },
    { files: 1, bytes: b.text.length, directories: 1 },
  );
  assert.deepEqual(await treeReceipt(archive([b, a]), signal()), r);
  for (const delta of [
    { uid: 0 },
    { gid: 0 },
    { mode: 0o600 },
    { text: 'changed' },
    { name: 'dir/other' },
  ])
    assert.notEqual(
      (await treeReceipt(archive([a, { ...b, ...delta }]), signal())).digest,
      r.digest,
    );
  assert.equal((await treeReceipt(archive([]), signal())).files, 0);
  assert.equal(
    (await treeReceipt(archive([{ name: './', type: 'directory' }]), signal())).directories,
    0,
  );
  assert.equal(
    (await treeReceipt(archive([{ name: 'empty-subdir', type: 'directory' }]), signal()))
      .directories,
    1,
  );
  for (const invalid of [
    [{ name: '../escape' }],
    [b, b],
    [{ ...b, mode: 0o4755 }],
    [{ name: '/absolute' }],
    [{ name: 'link', type: 'symlink' }],
    [{ name: 'parent' }, { name: 'parent/child' }],
  ])
    await assert.rejects(treeReceipt(archive(invalid), signal()));
});
test('encrypted package round trips across installation keys, validates real volume bytes, signatures and tampering', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'vey-app-'));
  const original = randomBytes(32),
    recovery = randomBytes(32);
  const vars = ['VEYOPS_APP_SIGNING_KEY', 'VEYOPS_APP_TRUSTED_KEY', 'VEYOPS_APP_REQUIRE_SIGNATURE'];
  const before = vars.map((k) => process.env[k]);
  const keys = generateKeyPairSync('ed25519');
  try {
    process.env[vars[0]] = keys.privateKey.export({ type: 'pkcs8', format: 'pem' }).toString();
    process.env[vars[1]] = keys.publicKey.export({ type: 'spki', format: 'pem' }).toString();
    process.env[vars[2]] = '1';
    const m = manifest();
    const bytes = await readBytes(archive([{ name: 'data', text: 'fixture data' }]));
    await writeFile(join(dir, 'volume-0.tar'), bytes);
    m.volumes.push({
      name: 'data',
      driver: 'local',
      copyable: true,
      writers: [],
      tree: await treeReceipt(Readable.from([bytes]), signal()),
      archive: {
        file: 'volume-0.tar',
        bytes: bytes.length,
        sha256: createHash('sha256').update(bytes).digest('hex'),
      },
    });
    m.containers[0].mounts = [{ kind: 'named', source: 'data', target: '/data', rw: true }];
    const file = join(dir, 'out.veyapp'),
      portable = join(dir, 'portable.veyapp');
    await seal(dir, m, file, original, signal());
    assert.equal((await readFile(file)).includes(Buffer.from(secret)), false);
    assert.equal(JSON.stringify(summary(m)).includes(secret), false);
    await pipeline(await rewrap(file, original, recovery), createWriteStream(portable));
    const fresh = async () => mkdtemp(join(dir, 'check-'));
    await assert.rejects(unpack(portable, original, await fresh(), signal()), /密钥/);
    assert.deepEqual(await unpack(portable, recovery, await fresh(), signal()), {
      manifest: m,
      signatureState: '已验证',
    });
    process.env[vars[1]] = generateKeyPairSync('ed25519')
      .publicKey.export({ type: 'spki', format: 'pem' })
      .toString();
    await assert.rejects(unpack(file, original, await fresh(), signal()), /签名/);
    delete process.env[vars[1]];
    await assert.rejects(unpack(file, original, await fresh(), signal()), /签名/);
    const corrupt = await readFile(portable);
    corrupt[corrupt.length - 1] ^= 1;
    await writeFile(portable, corrupt);
    await assert.rejects(unpack(portable, recovery, await fresh(), signal()), /解密|校验/);
    m.volumes[0].archive!.file = '../manifest.json';
    assert.throws(() => validateManifest(m));
  } finally {
    vars.forEach((k, i) => {
      if (before[i] === undefined) delete process.env[k];
      else process.env[k] = before[i];
    });
    await rm(dir, { force: true, recursive: true });
  }
});
function target() {
  const e = new DockerEngine({}, signal());
  const net = {
    Name: 'bridge',
    Id: 'bridge-id',
    Scope: 'local',
    Driver: 'bridge',
    Internal: false,
  };
  const db: Record<string, unknown> = {
    '/info': { ID: 'target' },
    '/version': { Os: 'linux', Arch: 'amd64' },
    '/containers/json?all=1': [],
    '/networks': [net],
    '/volumes': { Volumes: [] },
    ['/images/' + encodeURIComponent(img) + '/json']: {
      Id: img,
      Os: 'linux',
      Architecture: 'amd64',
    },
  };
  e.json = async <T>(p: string) => {
    if (!Object.hasOwn(db, p)) throw new EngineError(404);
    return db[p] as T;
  };
  return { e, db };
}
test('custom network mappings freeze one target identity per source network', async () => {
  const { e, db } = target(),
    m = manifest();
  m.networks.push({ name: 'orders', driver: 'bridge', internal: false });
  m.containers[0].networks = [{ name: 'orders', aliases: ['db'] }];
  const link = { Name: 'staging', Id: 'first', Scope: 'local', Driver: 'bridge', Internal: false };
  const builtin = (db['/networks'] as unknown[])[0];
  db['/networks'] = [builtin, link];
  const preview = (networkMap: Record<string, string>) =>
    restorePlan(e, m, { ...options, networkMap }, 'owner');
  const mapped = await preview({ orders: 'staging' });
  assert.deepEqual(mapped.blocks, []);
  assert.equal(mapped.networkSnapshot.staging, 'first');
  for (const mapping of [
    { orders: 'bridge' },
    { bridge: 'another' },
    { missing: 'staging' },
  ] as Record<string, string>[])
    assert.ok((await preview(mapping)).blocks.length);
  m.networks.push({ name: 'other', driver: 'bridge', internal: false });
  assert.match((await preview({ orders: 'other' })).blocks.join(), /同一目标/);
  m.networks.pop();
  db['/networks'] = [builtin, link, { ...link, Id: 'duplicate' }];
  assert.match((await preview({ orders: 'staging' })).blocks.join(), /不唯一/);
  db['/networks'] = [builtin, { ...link, Id: 'replacement' }];
  e.stream = async () => assert.fail('a changed target must stop before any writes');
  await assert.rejects(
    restoreApp(
      e,
      m,
      { ...options, networkMap: { orders: 'staging' } },
      'owner',
      '',
      mapped.fingerprint,
      journal,
    ),
    /目标状态已变化/,
  );
});
test('fixed published-port overrides retain the source binding and are rechecked after image transfer', async () => {
  const { e, db } = target(),
    m = manifest();
  m.containers[0].ports = [{ port: '80/tcp', ip: '127.0.0.1', host: '8050' }];
  const key = 'app/80/tcp/127.0.0.1/8050';
  const input = { ...options, portMap: { [key]: { ip: '127.0.0.1', host: '8051' } } };
  const invalidMappings: Array<Record<string, { ip: string; host: string }>> = [
    { unknown: { ip: '', host: '8051' } },
    { [key]: { ip: 'invalid', host: '80' } },
    { [key]: { ip: '', host: '0' } },
  ];
  for (const portMap of invalidMappings)
    await assert.rejects(restorePlan(e, m, { ...options, portMap }, 'owner'), /映射无效/);
  const p = await restorePlan(e, m, input, 'owner');
  assert.ok(p.actions.some((a) => a.kind === 'port' && a.action === '127.0.0.1:8051'));
  assert.equal(m.containers[0].ports[0].host, '8050');
  e.stream = async () => assert.fail('port conflict must prevent container creation');
  await assert.rejects(
    restoreApp(e, m, input, 'owner', '', p.fingerprint, async (kind) => {
      if (kind === 'image')
        db['/containers/json?all=1'] = [
          {
            Id: 'occupant',
            Names: ['/new'],
            Ports: [{ IP: '127.0.0.1', PublicPort: 8051, Type: 'tcp' }],
          },
        ];
    }),
    /目标端口已被占用/,
  );
});
test('restore preflight blocks missing data, incompatible platforms and conflicting ports; target drift aborts before writes', async () => {
  const { e, db } = target(),
    m = manifest();
  m.volumes = [{ name: 'data', driver: 'local', copyable: true, writers: [] }];
  const preview = async () => restorePlan(e, m, options, 'operation');
  assert.match((await preview()).blocks.join(), /缺少业务数据/);
  db['/volumes'] = { Volumes: [{ Name: 'data', Driver: 'nfs' }] };
  assert.match(
    (
      await restorePlan(e, m, { ...options, volumeMap: { data: 'data' } }, 'operation')
    ).blocks.join(),
    /驱动不同/,
  );
  assert.match(
    (await restorePlan(e, m, { ...options, empty: true }, 'operation')).warnings.join(),
    /已有同名卷/,
  );
  m.volumes = [];
  db['/version'] = { Os: 'linux', Arch: 'arm64' };
  assert.match((await preview()).blocks.join(), /平台不匹配/);
  db['/version'] = { Os: 'linux', Arch: 'amd64' };
  m.containers[0].ports = [{ port: '80/tcp', host: '8123', ip: '' }];
  const p = await preview();
  assert.equal(p.blocks.length, 0);
  db['/containers/json?all=1'] = [
    { Id: 'existing', Names: ['/other'], Ports: [{ PublicPort: 8123, Type: 'tcp' }] },
  ];
  assert.match((await preview()).blocks.join(), /端口冲突/);
  e.stream = async () => {
    assert.fail('preflight is read-only');
  };
  await assert.rejects(
    restoreApp(e, m, options, 'operation', '', p.fingerprint, journal),
    /目标状态已变化/,
  );
  delete db['/images/' + encodeURIComponent(img) + '/json'];
  assert.match((await preview()).blocks.join(), /缺少镜像/);
});
test('failed volume restores distinguish disk full, disconnect, verification and existing data; cleanup leaves other volumes intact', async () => {
  for (const fault of ['FULL', 'DISCONNECT', 'PREEXISTING', 'CORRUPT'] as const) {
    const { e, db } = target(),
      m = manifest(),
      owner = randomUUID(),
      candidate = 'veyops-move-' + owner + '-0',
      helper = 'b'.repeat(64),
      dir = await mkdtemp(join(tmpdir(), 'vey-app-fault-'));
    try {
      const bytes = await readBytes(archive([{ name: 'value', text: 'nonempty' }]));
      await writeFile(join(dir, 'volume-0.tar'), bytes);
      m.volumes = [
        {
          name: 'data',
          driver: 'local',
          copyable: true,
          writers: [],
          tree: await treeReceipt(Readable.from([bytes]), signal()),
          archive: {
            file: 'volume-0.tar',
            bytes: bytes.length,
            sha256: createHash('sha256').update(bytes).digest('hex'),
          },
        },
      ];
      m.containers[0].mounts = [{ kind: 'named', target: '/data', source: 'data', rw: true }];
      const sentinel = {
        Name: 'data',
        Driver: 'local',
        Labels: {},
        CreatedAt: 'old',
        Scope: 'local',
      };
      const staged = {
        Name: candidate,
        Driver: 'local',
        CreatedAt: 'new',
        Scope: 'local',
        Labels: { 'io.veyops.app-transfer': owner },
      };
      db['/volumes'] = { Volumes: [sentinel] };
      db['/volumes/data'] = sentinel;
      const visited: string[] = [],
        events: string[] = [];
      let writes = 0;
      const route: typeof e.stream = async (path, method = 'GET', body) => {
        visited.push(method + ' ' + path);
        let response: Buffer | Readable = Buffer.alloc(0);
        if (path === '/volumes/create') {
          db['/volumes'] = { Volumes: [sentinel, staged] };
          db['/volumes/' + candidate] = staged;
          response = Buffer.from(JSON.stringify(staged));
        } else if (path.startsWith('/containers/create?')) {
          const spec = JSON.parse((await readBytes(body!)).toString());
          assert.equal(spec.HostConfig.Mounts[0].Source, candidate);
          response = Buffer.from(JSON.stringify({ Id: helper }));
        } else if (path.startsWith('/containers/' + helper + '/archive?')) {
          if (method === 'GET')
            response =
              fault === 'PREEXISTING' || writes > 0
                ? archive([{ name: 'unknown-file', text: 'sentinel' }])
                : archive([]);
          else {
            writes++;
            await readBytes(body!);
            if (fault === 'FULL' || fault === 'DISCONNECT')
              throw Object.assign(new Error('injected error'), {
                code: fault === 'FULL' ? 'ENOSPC' : 'ECONNRESET',
              });
          }
        } else if (path === '/volumes/' + candidate + '?force=0' && method === 'DELETE') {
          db['/volumes'] = { Volumes: [sentinel] };
        } else assert.equal(path, '/containers/' + helper + '?force=0&v=1');
        return (Buffer.isBuffer(response) ? Readable.from([response]) : response) as Awaited<
          ReturnType<typeof e.stream>
        >;
      };
      e.stream = route;
      const plan = await restorePlan(e, m, options, owner);
      assert.deepEqual(plan.blocks, []);
      await assert.rejects(
        restoreApp(e, m, options, owner, dir, plan.fingerprint, async (_k, _n, status) => {
          events.push(status);
        }),
      );
      assert.equal(writes, fault === 'PREEXISTING' ? 0 : 1);
      assert.equal(events.at(-1), fault === 'DISCONNECT' ? 'UNKNOWN' : 'UNVERIFIED');
      await cleanupOwned(e, owner, journal);
      assert.deepEqual(db['/volumes'], { Volumes: [sentinel] });
      assert.ok(!visited.some((v) => v.includes('/volumes/data?')));
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
});
test(
  'two-daemon restoration of an encrypted app independently verifies a named volume and preserves its source',
  { skip: !process.env.TEST_DOCKER_CLASSIC_PAIR },
  async () => {
    const src = process.env.TEST_DOCKER_SOURCE_SOCKET!,
      dest = process.env.TEST_DOCKER_SOCKET!,
      tag = process.env.TEST_DOCKER_IMAGE!,
      s = AbortSignal.timeout(150000);
    const owner = randomUUID(),
      interrupted = randomUUID(),
      name = 'app-' + owner,
      vol = name + '-volume',
      sourceNetwork = name + '-source',
      targetNetwork = name + '-restored',
      stage = await mkdtemp(join(tmpdir(), 'vey-app-engine-'));
    let imageId = '',
      dataId = '',
      serviceId = '',
      sourceNetworkId = '',
      foreignHelper = '',
      oldVolume = false;
    const raw = async (e: DockerEngine, path: string, body: object) =>
      JSON.parse(
        (
          await readBytes(
            await e.stream(path, 'POST', Readable.from([JSON.stringify(body)]), {
              'Content-Type': 'application/json',
            }),
          )
        ).toString(),
      );
    try {
      await withLocalEngine(src, s, async (source) =>
        withLocalEngine(dest, s, async (target) => {
          const image = await inspectImage(source, tag);
          assert.ok(image);
          imageId = image.Id;
          const api = new DockerResources(source);
          await raw(source, '/volumes/create', { Name: vol, Driver: 'local' });
          await raw(target, '/volumes/create', { Name: vol, Driver: 'local' });
          oldVolume = true;
          // Seed a real filesystem through a running application; its file does not originate from our backup implementation.
          dataId = await api.create(name + '-data', {
            Image: imageId,
            Cmd: [
              'sh',
              '-ec',
              'mkdir -p /data/dir; printf known-value > /data/dir/value; chown 123:456 /data/dir/value; chmod 640 /data/dir/value; exec sleep 600',
            ],
            HostConfig: { Mounts: [{ Type: 'volume', Source: vol, Target: '/data' }] },
          });
          sourceNetworkId = (
            await raw(source, '/networks/create', { Name: sourceNetwork, Driver: 'bridge' })
          ).Id;
          serviceId = await api.create(name + '-web', {
            Image: imageId,
            ExposedPorts: { '8080/tcp': {} },
            Cmd: ['sleep', '600'],
            HostConfig: {
              NetworkMode: sourceNetwork,
              PortBindings: { '8080/tcp': [{ HostIp: '127.0.0.1', HostPort: '28671' }] },
            },
            NetworkingConfig: { EndpointsConfig: { [sourceNetwork]: { Aliases: ['web-api'] } } },
          });
          await api.control(dataId, 'START');
          await api.control(serviceId, 'START');
          const input = { ids: [dataId, serviceId], volumes: [vol], quiesced: true, offline: true };
          assert.match((await capturePlan(source, input)).blocks.join(), /写入/);
          await api.control(dataId, 'STOP');
          // The daemon can acknowledge STOP before its list snapshot catches up with inspect.
          // Wait only for our writer. A different writer must still block the capture below.
          for (let attempt = 0; ; attempt++) {
            const state = (await api.container(dataId)).State.Status;
            const listed = (await listContainers(source)).find((c) => c.Id === dataId)?.State;
            if (state === 'exited' && listed === 'exited') break;
            if (attempt >= 50) assert.fail(`writer did not exit: inspect=${state}, list=${listed}`);
            await delay(100, undefined, { signal: s });
          }
          const p = await capturePlan(source, input);
          assert.deepEqual(p.blocks, []);
          const m = await captureApp(source, input, owner, stage, p.fingerprint, journal);
          assert.equal(m.volumes[0].tree?.files, 1);
          assert.equal(m.volumes[0].tree?.bytes, 11);
          const file = join(stage, 'output'),
            unpacked = join(stage, 'in');
          await mkdir(unpacked);
          const key = randomBytes(32);
          await seal(stage, m, file, key, s);
          const { manifest: portable } = await unpack(file, key, unpacked, s);
          // Prove offline restore does not rely on a preloaded image.
          if (await inspectImage(target, imageId)) await removeImage(target, imageId);
          assert.equal(await inspectImage(target, imageId), undefined);
          const restoreOptions = {
            ...options,
            start: true,
            networkMap: { [sourceNetwork]: targetNetwork },
            portMap: {
              [[name + '-web', '8080/tcp', '127.0.0.1', '28671'].join('/')]: {
                ip: '127.0.0.1',
                host: '28672',
              },
            },
          };
          // Break the actual HTTP upload on the instrumented connection. Capture and the
          // confirmed retry below independently exercise the configured native transfer.
          const nativeBinary = process.env.VEYOPS_APP_TRANSFER_GO_BINARY;
          const originalStream = target.stream.bind(target);
          let cuts = 0;
          const interruptedPlan = await restorePlan(target, portable, restoreOptions, interrupted);
          assert.deepEqual(interruptedPlan.blocks, []);
          target.stream = async (path, method, body, headers) => {
            if (method === 'PUT' && path.includes('/archive?') && body) {
              cuts++;
              const partial = Readable.from(
                (async function* () {
                  for await (const chunk of body) {
                    yield Buffer.from(chunk).subarray(0, 256);
                    await new Promise((resolve) => setTimeout(resolve, 40));
                    throw Object.assign(new Error('fixture lost upload'), { code: 'ECONNRESET' });
                  }
                })(),
              );
              return originalStream(path, method, partial, headers);
            }
            return originalStream(path, method, body, headers);
          };
          try {
            delete process.env.VEYOPS_APP_TRANSFER_GO_BINARY;
            await assert.rejects(
              restoreApp(
                target,
                portable,
                restoreOptions,
                interrupted,
                unpacked,
                interruptedPlan.fingerprint,
                journal,
              ),
            );
          } finally {
            target.stream = originalStream;
            if (nativeBinary) process.env.VEYOPS_APP_TRANSFER_GO_BINARY = nativeBinary;
          }
          assert.equal(cuts, 1);
          await assert.rejects(requireCleanRestore(target, interrupted), /候选资源/);
          assert.equal((await inspectImage(target, imageId))?.Id, imageId);
          const foreignDir = join(stage, 'foreign');
          await mkdir(foreignDir);
          await writeFile(join(foreignDir, 'marker'), 'external-bind');
          const receiver = new DockerResources(target);
          foreignHelper = await receiver.create(name + '-other', {
            Image: imageId,
            Labels: { 'io.veyops.app-transfer': 'helper-' + randomUUID() },
            Cmd: [
              'sh',
              '-ec',
              'test "$(cat /bind/marker)" = external-bind && echo external-volume > /external/marker',
            ],
            HostConfig: {
              Mounts: [
                { Type: 'bind', Source: foreignDir, Target: '/bind', ReadOnly: true },
                { Type: 'volume', Source: vol, Target: '/external' },
              ],
            },
          });
          await receiver.control(foreignHelper, 'START');
          assert.equal(
            (await raw(target, '/containers/' + foreignHelper + '/wait', {})).StatusCode,
            0,
          );
          await cleanupOwned(target, interrupted, journal);
          await requireCleanRestore(target, interrupted);
          const plan = await restorePlan(target, portable, restoreOptions, owner);
          assert.ok(plan.actions.some((a) => a.kind === 'image' && a.action === '复用固定 ID'));
          assert.deepEqual(plan.blocks, []);
          assert.match(plan.warnings.join(), /同名卷/);
          const events: string[] = [];
          await restoreApp(
            target,
            portable,
            restoreOptions,
            owner,
            unpacked,
            plan.fingerprint,
            async (k, n, status) => {
              events.push(k + ':' + n + ':' + status);
            },
          );
          assert.ok(events.includes('volume:' + vol + ':VERIFIED'));
          assert.ok(events.includes('container:' + name + '-web:RUNNING'));
          assert.equal((await api.container(dataId)).State.Status, 'exited');
          assert.equal((await api.container(serviceId)).State.Status, 'running');
          const candidate = 'veyops-move-' + owner + '-0';
          const restored = await receiver.byName<{
            HostConfig: { PortBindings: Record<string, { HostIp: string; HostPort: string }[]> };
            NetworkSettings: { Networks: Record<string, { NetworkID: string; Aliases: string[] }> };
          }>(name + '-web');
          assert.ok(restored);
          assert.deepEqual(restored.HostConfig.PortBindings['8080/tcp'], [
            { HostIp: '127.0.0.1', HostPort: '28672' },
          ]);
          const endpoint = restored.NetworkSettings.Networks[targetNetwork];
          assert.equal(
            endpoint.NetworkID,
            (await receiver.network<{ Id: string }>(targetNetwork)).Id,
          );
          assert.ok(endpoint.Aliases.includes('web-api'));
          assert.equal(restored.NetworkSettings.Networks[sourceNetwork], undefined);
          // Have a separate process check actual numeric uid/gid, mode, relative path and content after restoration.
          const verifier = await receiver.create(name + '-check', {
            Image: imageId,
            Cmd: [
              'sh',
              '-ec',
              'test "$(cat /verify/dir/value)" = known-value && test "$(stat -c %u:%g:%a /verify/dir/value)" = 123:456:640 && test "$(cat /external/marker)" = external-volume',
            ],
            HostConfig: {
              Mounts: [
                { Type: 'volume', Source: candidate, Target: '/verify', ReadOnly: true },
                { Type: 'volume', Source: vol, Target: '/external', ReadOnly: true },
              ],
            },
          });
          try {
            await receiver.control(verifier, 'START');
            const waited = await raw(target, '/containers/' + verifier + '/wait', {});
            assert.equal(waited.StatusCode, 0);
          } finally {
            await receiver.removeStopped(verifier);
          }
          assert.equal((await receiver.container(foreignHelper)).Id, foreignHelper);
          assert.equal(await readFile(join(foreignDir, 'marker'), 'utf8'), 'external-bind');
          assert.equal((await receiver.volume<{ Name: string }>(vol)).Name, vol);
        }),
      );
    } finally {
      await withLocalEngine(dest, AbortSignal.timeout(30000), async (e) => {
        await cleanupOwned(e, interrupted, journal);
        await cleanupOwned(e, owner, journal);
        if (foreignHelper)
          await readBytes(await e.stream('/containers/' + foreignHelper + '?force=1', 'DELETE'));
        if (oldVolume) await readBytes(await e.stream('/volumes/' + vol, 'DELETE'));
      });
      await withLocalEngine(src, AbortSignal.timeout(30000), async (e) => {
        for (const id of [dataId, serviceId].filter(Boolean))
          await readBytes(await e.stream('/containers/' + id + '?force=1', 'DELETE'));
        if (sourceNetworkId)
          await readBytes(await e.stream('/networks/' + sourceNetworkId, 'DELETE'));
        if (dataId) await readBytes(await e.stream('/volumes/' + vol, 'DELETE'));
      });
      await rm(stage, { recursive: true, force: true });
    }
  },
);
