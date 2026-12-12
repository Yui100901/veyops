import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash, randomUUID } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Readable } from 'node:stream';
import {
  DockerEngine,
  EngineError,
  readBytes,
  withLocalEngine,
} from '../infrastructure/docker/engine';
import { DockerResources } from '../infrastructure/docker/resources';
import {
  inspectImage,
  loadImage,
  removeImage,
  tagImage,
  pushImage,
  registryAuthHeader,
} from '../infrastructure/docker/images';
import { fleetInventory, reclaim } from '../infrastructure/docker/fleet-inventory';
import { layerEvidence } from '../infrastructure/docker/fleet-diagnostics';
import { exportSet, setPlan } from '../modules/docker-fleet/image-set';
import {
  sources,
  destination,
  engineAddress,
  syncItem,
  syncPreview,
} from '../modules/docker-fleet/sync';
import { nearby } from '../modules/docker-fleet/evidence';
const hex = (s: string) => 'sha256:' + createHash('sha256').update(s).digest('hex');
const config = hex('app'),
  container = 'c'.repeat(64),
  signal = () => AbortSignal.timeout(30000);
function engine() {
  const e = new DockerEngine({}, signal());
  const db: Record<string, unknown> = {};
  e.json = async <T>(path: string) => {
    if (!Object.hasOwn(db, path)) throw new EngineError(404);
    return structuredClone(db[path]) as T;
  };
  return { e, db };
}
test('registry sync pins the selected platform and protects changed tags; retries verify before pulling or pushing', async () => {
  const { e, db } = engine(),
    from = { address: 'registry.test' },
    to = { address: 'dest.test' },
    source = { repository: 'team/app', tag: 'v1' },
    dest = destination(source, 'mirror');
  assert.deepEqual(sources(['team/app:v1', 'team/app:v1']), [source]);
  assert.throws(() => sources(['../invalid:v1']));
  assert.equal(engineAddress('intranet'), 'intranet:443');
  const asset = JSON.stringify({ schemaVersion: 2, config: { digest: config }, layers: [] }),
    amd = hex(asset);
  let index = JSON.stringify({
      schemaVersion: 2,
      manifests: [
        { digest: amd, platform: { os: 'linux', architecture: 'amd64' } },
        { digest: hex('arm'), platform: { os: 'linux', architecture: 'arm64' } },
      ],
    }),
    issue = 0,
    remote = false;
  const original = global.fetch;
  global.fetch = async (input) => {
    const u = new URL(String(input));
    if (issue)
      return new Response('', {
        status: issue,
        headers: { 'docker-distribution-api-version': 'registry/2.0' },
      });
    if (u.hostname === to.address)
      return remote
        ? new Response(asset)
        : new Response('', {
            status: 404,
            headers: { 'docker-distribution-api-version': 'registry/2.0' },
          });
    return new Response(u.pathname.endsWith('/v1') ? index : asset);
  };
  db['/info'] = { ID: 'daemon' };
  db['/version'] = { Os: 'linux', Arch: 'amd64' };
  const inspect = (name: string) => '/images/' + encodeURIComponent(name) + '/json';
  const ref = 'dest.test/mirror/team/app:v1',
    pinned = 'registry.test/team/app@' + amd,
    i = { Id: config, Os: 'linux', Architecture: 'amd64' };
  let pull = 0,
    push = 0;
  e.stream = async (path) => {
    let data = '';
    if (path.startsWith('/images/create?')) {
      pull++;
      assert.ok(decodeURIComponent(path).includes(amd));
      db[inspect(pinned)] = i;
    } else if (path.includes('/tag?')) db[inspect(ref)] = i;
    else if (path.includes('/push?')) {
      push++;
      remote = true;
      data = JSON.stringify({ aux: { Tag: 'v1', Digest: amd } }) + '\n';
    } else assert.fail(path);
    return Readable.from([Buffer.from(data)]) as Awaited<ReturnType<typeof e.stream>>;
  };
  try {
    const p = await syncPreview(e, from, to, source, dest, 'linux/amd64', false, signal());
    assert.equal(p.manifest, amd);
    assert.equal(p.index, hex(index));
    const r = await syncItem(e, p, from, to, signal());
    assert.equal(r.digest, amd);
    assert.equal((await syncItem(e, p, from, to, signal(), r.digest)).skipped, true);
    assert.deepEqual([pull, push], [1, 1]);
    index += ' ';
    await assert.rejects(syncItem(e, p, from, to, signal(), r.digest), /源标签已变化/);
    issue = 429;
    await assert.rejects(
      syncPreview(e, from, to, source, dest, 'linux/amd64', false, signal()),
      /限流/,
    );
    issue = 403;
    await assert.rejects(
      syncPreview(e, from, to, source, dest, 'linux/amd64', false, signal()),
      /鉴权/,
    );
  } finally {
    global.fetch = original;
  }
});
test('fleet cleanup distinguishes stopped references, shared images, same-name replacements and ambiguous disconnects', async () => {
  const { e, db } = engine(),
    time = '2026-01-02T00:00:00Z',
    first = { Name: 'data', CreatedAt: '2026-01-01T00:00:00Z', Driver: 'local', Scope: 'local' },
    second = { ...first, Name: 'other' };
  db['/info'] = { ID: 'engine', SystemTime: time };
  db['/images/json?all=1'] = [{ Id: config, RepoTags: ['a:one', 'a:two'], Size: 300, Created: 1 }];
  db['/volumes'] = { Volumes: [first, second] };
  db['/containers/json?all=1'] = [];
  db['/system/df?type=image&type=volume'] = {
    Images: [],
    Volumes: [{ Name: 'data', UsageData: { Size: 100, RefCount: 0 } }],
  };
  const p = (await fleetInventory(e)).find((r) => r.name === 'data')!;
  assert.equal(p.releasable, 100);
  assert.ok((await fleetInventory(e))[0].refs.length);
  const calls: string[] = [];
  e.stream = async (path) => {
    calls.push(path);
    throw Object.assign(Error('disconnected'), { code: 'ECONNRESET' });
  };
  db['/containers/json?all=1'] = [
    {
      Id: container,
      ImageID: config,
      State: 'exited',
      Names: ['/db'],
      Mounts: [{ Type: 'volume', Name: 'data' }],
    },
  ];
  let live = (await fleetInventory(e)).find((r) => r.name === 'data');
  assert.equal((await reclaim(e, p, live)).status, 'SKIPPED');
  assert.equal(calls.length, 0);
  db['/containers/json?all=1'] = [];
  db['/volumes'] = { Volumes: [{ ...first, CreatedAt: '2026-01-01T23:59:00Z' }, second] };
  live = (await fleetInventory(e)).find((r) => r.name === 'data');
  assert.equal((await reclaim(e, p, live)).status, 'SKIPPED');
  assert.equal(calls.length, 0);
  assert.equal((await reclaim(e, p, p)).status, 'ABSENT');
  assert.deepEqual(calls, ['/volumes/data?force=0']);
  e.json = async () => {
    throw Error('offline');
  };
  assert.equal((await reclaim(e, p, p)).status, 'UNKNOWN');
  assert.ok(calls.every((p) => !p.includes('other') && !p.includes('prune')));
});
test('diagnostic evidence reports shared diff IDs and leaves unknown sizes and incomplete samples explicit', async () => {
  const { e, db } = engine(),
    b = hex('other'),
    layer = hex('shared');
  db['/info'] = { ID: 'engine' };
  db['/images/json?all=1'] = [{ Id: config }, { Id: b, RepoTags: ['test:a'], Size: 100 }];
  for (const id of [b, config])
    db['/images/' + encodeURIComponent(id) + '/json'] = { Id: id, RootFS: { Layers: [layer] } };
  db['/containers/' + container + '/json'] = { Id: container, RestartCount: 3 };
  db['/system/df?type=image'] = { Images: [{ Id: b, SharedSize: 0 }] };
  const r = await layerEvidence(e, undefined, [container]);
  assert.equal(r.images[1].sharedBytes, 0);
  assert.deepEqual(r.sharedLayers, [{ layer, images: [config, b] }]);
  assert.equal(r.restarts[container], 3);
  assert.equal(r.images[0].sharedBytes, null);
  assert.deepEqual(r.images[0].tags, []);
  assert.deepEqual(
    nearby(['noise', 'before', 'ERROR [REDACTED]', 'after', 'ordinary']).map((r) => r.line),
    [2, 3, 4],
  );
});
test(
  'two-daemon restoration imports a verified native multi-image set with distinct immutable images',
  { skip: !process.env.TEST_DOCKER_CLASSIC_PAIR },
  async () => {
    const src = process.env.TEST_DOCKER_SOURCE_SOCKET!,
      dst = process.env.TEST_DOCKER_SOCKET!,
      name = 'vey-fleet-' + randomUUID(),
      refs = [name + ':one', name + ':two'],
      dir = await mkdtemp(join(tmpdir(), 'vey-fleet-')),
      file = join(dir, 'set.tar.gz');
    const sig = AbortSignal.timeout(90000);
    let cid = '';
    try {
      await withLocalEngine(src, sig, async (source) =>
        withLocalEngine(dst, sig, async (target) => {
          const image = await inspectImage(source, process.env.TEST_DOCKER_IMAGE!);
          assert.ok(image);
          await tagImage(source, image.Id, refs[0]);
          const api = new DockerResources(source);
          cid = await api.create(name, { Image: image.Id, Cmd: ['true'] });
          await readBytes(
            await source.stream(
              '/commit?' + new URLSearchParams({ container: cid, repo: name, tag: 'two' }),
              'POST',
            ),
          );
          const plan = await setPlan(source, refs);
          assert.notEqual(plan.images[0].id, plan.images[1].id);
          for (const r of refs) assert.equal(await inspectImage(target, r), undefined);
          const out = await exportSet(source, plan, file);
          assert.ok(out.bytes > 0 && /^[a-f0-9]{64}$/.test(out.sha256));
          await loadImage(target, createReadStream(file));
          for (const i of plan.images)
            assert.equal((await inspectImage(target, i.reference))?.Id, i.id);
        }),
      );
    } finally {
      for (const socket of [src, dst])
        await withLocalEngine(socket, AbortSignal.timeout(15000), async (e) => {
          if (socket === src && cid) await new DockerResources(e).removeStopped(cid);
          for (const r of refs.reverse()) if (await inspectImage(e, r)) await removeImage(e, r);
        });
      await rm(dir, { recursive: true, force: true });
    }
  },
);

test(
  'live private registry batch selects an immutable platform, pushes a renamed tag, and resumes by verification',
  { skip: !process.env.TEST_FLEET_TLS_REGISTRY },
  async () => {
    const address = process.env.TEST_FLEET_TLS_REGISTRY!,
      socket = process.env.TEST_DOCKER_SOCKET!;
    assert.match(address, /^127\.0\.0\.1:\d+$/);
    const from = {
        address,
        login: { username: 'runner', password: process.env.TEST_DOCKER_REGISTRY_PASSWORD! },
      },
      source = { repository: 'fleet/source', tag: 'v1' },
      dest = destination(source, 'copy'),
      name = address + '/' + source.repository + ':v1',
      target = address + '/' + dest.repository + ':v1';
    await withLocalEngine(socket, AbortSignal.timeout(90000), async (e) => {
      const image = await inspectImage(e, process.env.TEST_DOCKER_IMAGE!);
      assert.ok(image);
      try {
        await tagImage(e, image.Id, name);
        await pushImage(
          e,
          address + '/' + source.repository,
          'v1',
          registryAuthHeader(address, from.login),
        );
        const plan = await syncPreview(e, from, from, source, dest, 'linux/amd64', false, e.signal);
        await assert.rejects(
          syncPreview(
            e,
            { address, login: { username: 'runner', password: 'invalid' } },
            from,
            source,
            dest,
            'linux/amd64',
            false,
            e.signal,
          ),
        );
        const done = await syncItem(e, plan, from, from, e.signal);
        assert.ok(!done.skipped);
        assert.equal((await inspectImage(e, target))?.Id, image.Id);
        assert.ok((await syncItem(e, plan, from, from, e.signal, done.digest)).skipped);
        const second = process.env.TEST_FLEET_SECOND_SOCKET;
        if (second) {
          await withLocalEngine(second, e.signal, async (peer) => {
            const engines = [e, peer];
            const infos = await Promise.all(
              engines.map((engine) => new DockerResources(engine).info()),
            );
            assert.ok(infos[0].ID && infos[1].ID && infos[0].ID !== infos[1].ID);
            const localDest = destination(source, 'paired');
            const ref = address + '/' + localDest.repository + ':' + localDest.tag;
            const plans = await Promise.all(
              engines.map((engine) =>
                syncPreview(
                  engine,
                  from,
                  undefined,
                  source,
                  localDest,
                  'linux/amd64',
                  false,
                  engine.signal,
                ),
              ),
            );
            const unauthorized = { address, login: { username: 'runner', password: 'invalid' } };
            try {
              const results = await Promise.allSettled(
                engines.map((engine, i) =>
                  syncItem(
                    engine,
                    plans[i],
                    i === 0 ? from : unauthorized,
                    undefined,
                    engine.signal,
                  ),
                ),
              );
              assert.deepEqual(
                results.map((r) => r.status),
                ['fulfilled', 'rejected'],
              );
              assert.equal((await inspectImage(e, ref))?.Id, image.Id);
              assert.equal(await inspectImage(peer, ref), undefined);
              for (const [index, result] of results.entries()) {
                if (result.status === 'rejected') {
                  await syncItem(
                    engines[index],
                    plans[index],
                    from,
                    undefined,
                    engines[index].signal,
                  );
                }
              }
              for (const engine of engines)
                assert.equal((await inspectImage(engine, ref))?.Id, image.Id);
            } finally {
              for (const engine of engines)
                if (await inspectImage(engine, ref)) await removeImage(engine, ref);
            }
          });
        }
      } finally {
        for (const ref of [name, target]) if (await inspectImage(e, ref)) await removeImage(e, ref);
      }
    });
  },
);
