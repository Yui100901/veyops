import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import test from 'node:test';
import { DockerResources } from '../infrastructure/docker/resources';
import { withLocalEngine } from '../infrastructure/docker/engine';
import {
  prepareRecreation,
  type RecreationInspect,
} from '../infrastructure/docker/recreation-plan';
import {
  replaceContainer,
  recoverContainer,
  previousName,
  type RecreationReceipt,
} from '../infrastructure/docker/recreation';
import { inspectImage } from '../infrastructure/docker/images';

const id = 'a'.repeat(64),
  created = 'b'.repeat(64),
  image = 'sha256:' + 'c'.repeat(64);
function fixture(running = true) {
  const original: RecreationInspect = {
    Id: id,
    Image: image,
    Name: '/app',
    RestartCount: 0,
    Config: { Image: 'app:latest', Hostname: id.slice(0, 12), Env: ['PASSWORD=secret-fixture'] },
    HostConfig: { NetworkMode: 'front' },
    Mounts: [
      { Type: 'volume', Source: '/host/docker', Name: 'vol', Destination: '/data', RW: true },
    ],
    NetworkSettings: { Ports: {}, Networks: { front: { NetworkID: 'network', Aliases: ['app'] } } },
    State: {
      Status: running ? 'running' : 'exited',
      Running: running,
      StartedAt: '1',
      FinishedAt: '0',
    },
  };
  const rows = new Map([[id, original]]);
  const state = { engine: 'daemon', health: 'healthy', failStart: false, failRestore: false };
  const api = {
    info: async () => ({ ID: state.engine }),
    network: async () => ({ Id: 'network', Name: 'front' }),
    volume: async () => ({ Name: 'vol', Driver: 'local', CreatedAt: '1' }),
    containers: async () => [],
    image: async () => ({ Id: image, Os: 'linux' }),
    container: async (key: string) => {
      const c = rows.get(key);
      if (!c) throw Error('missing');
      return structuredClone(c);
    },
    byName: async (key: string) =>
      structuredClone([...rows.values()].find((c) => c.Name === '/' + key || c.Id === key) ?? null),
    create: async (
      name: string,
      body: RecreationInspect['Config'] & { HostConfig: { Mounts: Array<{ Source?: string }> } },
    ) => {
      assert.equal(body.HostConfig.Mounts[0]?.Source, 'vol');
      rows.set(created, {
        ...structuredClone(original),
        Config: body,
        Id: created,
        Name: '/' + name,
        State: { ...original.State, Status: 'created', Running: false },
      });
      return created;
    },
    rename: async (key: string, name: string) => {
      if ([...rows.values()].some((c) => c.Name === '/' + name)) throw Error('name in use');
      rows.get(key)!.Name = '/' + name;
    },
    control: async (key: string, action: string) => {
      if (key === created && action === 'START' && state.failStart) throw Error('port unavailable');
      if (key === id && action === 'START' && state.failRestore) throw Error('disconnected');
      const c = rows.get(key)!;
      c.State.Running = action === 'START';
      c.State.Status = c.State.Running ? 'running' : 'exited';
      if (key === created && c.State.Running) c.State.Health = { Status: state.health };
    },
    removeStopped: async (key: string) => {
      assert.equal(key, created);
      assert.equal(rows.get(key)?.State.Running, false);
      rows.delete(key);
    },
  } as unknown as DockerResources;
  return { api, rows, original, state };
}
async function plan(api: DockerResources) {
  const { summary, fingerprint } = await prepareRecreation(api, id);
  const r: RecreationReceipt = {
    id: randomUUID(),
    summary,
    fingerprint,
    candidateId: null,
    cutover: false,
  };
  const save: Parameters<typeof replaceContainer>[2] = async (p) => {
    if (p.cutover) r.cutover = true;
    if (p.candidateId) r.candidateId = p.candidateId;
  };
  return { r, save };
}
test('preview protects secrets, names, immutable identity and refuses unsupported ownership and mounts', async () => {
  const { api, original } = fixture();
  const { r, save } = await plan(api);
  assert.doesNotMatch(JSON.stringify(r), /secret-fixture/);
  original.Config.Env = ['CHANGED=1'];
  await assert.rejects(replaceContainer(api, r, save, AbortSignal.timeout(1000)), /过期/);
  assert.equal(original.State.Running, true);
  original.HostConfig.AutoRemove = true;
  await assert.rejects(plan(api), /自动删除/);
  original.HostConfig.AutoRemove = false;
  original.Config.Labels = { 'com.docker.compose.project': 'app' };
  await assert.rejects(plan(api), /Compose/);
  delete original.Config.Labels;
  original.NetworkSettings.Networks.front!.IPAMConfig = { IPv4Address: '192.0.2.10' };
  await assert.rejects(plan(api), /固定地址/);
});
test('replace preserves named network, pins anonymous volumes and retains original status', async () => {
  for (const running of [false, true]) {
    const { api, original, rows } = fixture(running);
    const { r, save } = await plan(api);
    assert.equal(
      await replaceContainer(api, r, save, AbortSignal.timeout(1000)),
      running ? 'HEALTHY' : 'STOPPED',
    );
    assert.equal(original.Name, '/' + previousName(r.id));
    assert.equal(original.State.Running, false);
    assert.equal(rows.get(created)?.Name, '/app');
    assert.equal(rows.get(created)?.State.Running, running);
  }
});
test('startup failure, unhealthy and health timeout recover exact original without removing volumes', async () => {
  for (const failure of ['start', 'starting', 'unhealthy']) {
    const { api, original, rows, state } = fixture();
    const { r, save } = await plan(api);
    state.health = failure;
    state.failStart = failure === 'start';
    await assert.rejects(
      replaceContainer(api, r, save, AbortSignal.timeout(1000), async () => {}, 0),
    );
    if (failure === 'start') {
      state.engine = 'different';
      await assert.rejects(recoverContainer(api, r), /引擎身份/);
      assert.ok(rows.has(created));
      state.engine = 'daemon';
      state.failRestore = true;
      await assert.rejects(recoverContainer(api, r));
      state.failRestore = false;
    }
    assert.equal(await recoverContainer(api, r), 'RESTORED_RUNNING');
    assert.deepEqual([...rows.keys()], [id]);
    assert.equal(original.Name, '/app');
    assert.equal(original.State.Running, true);
    // Another recovery attempt observes the previous successful restoration.
    assert.equal(await recoverContainer(api, r), 'RESTORED_RUNNING');
  }
});
test('recovery refuses an unrelated namesake or externally renamed candidate', async () => {
  const { api, rows, state } = fixture();
  const { r, save } = await plan(api);
  state.failStart = true;
  await assert.rejects(replaceContainer(api, r, save, AbortSignal.timeout(1000)));
  rows.get(created)!.Name = '/moved';
  rows.set('other', {
    ...structuredClone(rows.get(created)!),
    Id: 'other',
    Config: { Image: 'foreign' },
    Name: '/app',
  });
  await assert.rejects(recoverContainer(api, r), /候选仍存在/);
  assert.ok(rows.has('other') && rows.has(created) && rows.has(id));
});

test(
  'live Docker rebuild preserves a stopped or running instance and restores the old ID after a failed health check',
  { skip: !process.env.TEST_DOCKER_SOCKET || !process.env.TEST_DOCKER_IMAGE },
  async () => {
    await withLocalEngine(
      process.env.TEST_DOCKER_SOCKET!,
      AbortSignal.timeout(120_000),
      async (e) => {
        const api = new DockerResources(e),
          ref = process.env.TEST_DOCKER_IMAGE!;
        if (!(await inspectImage(e, ref))) await api.pull(ref, 'e30');
        for (const mode of ['stopped', 'healthy', 'unhealthy']) {
          const name = 'veyops-recreation-' + randomUUID();
          const original = await api.create(name, {
            Image: ref,
            Cmd: ['sleep', '180'],
            Healthcheck: {
              Test: ['CMD', mode === 'unhealthy' ? 'false' : 'true'],
              Interval: 1_000_000_000,
              Timeout: 1_000_000_000,
              Retries: 1,
            },
          });
          const ids = [original];
          try {
            if (mode !== 'stopped') await api.control(original, 'START');
            const { summary, fingerprint } = await prepareRecreation(api, original);
            const r: RecreationReceipt = {
              id: randomUUID(),
              summary,
              fingerprint,
              cutover: false,
              candidateId: null,
            };
            const work = replaceContainer(
              api,
              r,
              async (p) => {
                if (p.cutover) r.cutover = true;
                if (p.candidateId) {
                  r.candidateId = p.candidateId;
                  ids.push(p.candidateId);
                }
              },
              e.signal,
            );
            if (mode === 'unhealthy') {
              await assert.rejects(work, /健康检查/);
              assert.equal(await recoverContainer(api, r), 'RESTORED_RUNNING');
              assert.equal((await api.byName<RecreationInspect>(name))?.Id, original);
            } else {
              assert.equal(await work, mode === 'healthy' ? 'HEALTHY' : 'STOPPED');
              assert.equal((await api.byName<RecreationInspect>(name))?.Id, r.candidateId);
            }
          } finally {
            for (const target of ids) {
              const c = await api.byName<RecreationInspect>(target);
              if (c) {
                if (c.State.Running) await api.control(target, 'STOP');
                await api.removeStopped(target);
              }
            }
          }
        }
      },
    );
  },
);
