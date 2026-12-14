import { activateGoRelease } from '../modules/pipelines/go-release-activation';
import { releaseWorker } from '../modules/pipelines/go-release-worker';
import { targetRuntimeEvidence } from '../modules/deployments/engine-runtime-evidence';
import { SshService } from '../infrastructure/ssh/ssh.service';
import assert from 'node:assert/strict';
import test from 'node:test';
import { mkdtemp, mkdir, rm, symlink, writeFile, readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { randomUUID } from 'node:crypto';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { extract } from 'tar-stream';
import { withLocalEngine, readBytes, type DockerEngine } from '../infrastructure/docker/engine';
import {
  buildContext,
  localContextFiles,
  remoteContextFiles,
} from '../infrastructure/docker/build-context';
import { buildDockerImage } from '../infrastructure/docker/build-image';
import { composePlan } from '../infrastructure/docker/compose-plan';
import { applyCompose, pinComposeImages } from '../infrastructure/docker/compose-release';
import { DockerResources } from '../infrastructure/docker/resources';
import { inspectImage, removeImage } from '../infrastructure/docker/images';
import { fixtureSftp } from './helpers/compose-engine-fixture';
import type { SFTPWrapper } from 'ssh2';

test('Docker context honors Dockerfile-specific ignores and ordered exceptions without reading excluded files', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'veyops-tar-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  await mkdir(join(root, 'private'));
  for (const [name, text] of Object.entries({
    Dockerfile: 'FROM scratch',
    '.dockerignore': '*',
    'Dockerfile.dockerignore': 'private/**\n!private/ok\n.env\n',
    '.env': 'excluded',
    'private/credential': 'excluded',
    'private/ok': 'included',
  }))
    await writeFile(join(root, name), text);
  const opened: string[] = [];
  const fs = {
    ...localContextFiles,
    open: (path: string) => {
      opened.push(path);
      return localContextFiles.open(path);
    },
  };
  const { start } = await buildContext(fs, root, 'Dockerfile', new AbortController().signal);
  const names: string[] = [];
  const unpack = extract();
  unpack.on('entry', (header, stream, next) => {
    names.push(header.name);
    stream.resume();
    stream.once('end', next);
  });
  await pipeline(start(), unpack);
  assert.ok(names.includes('Dockerfile'));
  assert.ok(names.includes('private/ok'));
  for (const name of ['private/credential', '.env']) {
    assert.ok(!names.includes(name));
    assert.ok(!opened.includes(join(root, name)));
  }
  await symlink('/etc/passwd', join(root, 'Badfile'));
  await assert.rejects(buildContext(fs, root, 'Badfile', new AbortController().signal), /控制文件/);
  for (const file of ['../Dockerfile', '..\\Dockerfile', 'C:/Dockerfile', '/Dockerfile'])
    await assert.rejects(buildContext(fs, root, file, new AbortController().signal), /超出工作区/);
});
test('local and SFTP build adapters stop on stream failure, reject stale tags and respect cancellation', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'veyops-build-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  await writeFile(join(root, 'Dockerfile'), 'FROM scratch\n');
  const id = 'sha256:' + 'b'.repeat(64);
  for (const input of ['local', 'sftp']) {
    const files =
      input === 'local'
        ? localContextFiles
        : ((await fixtureSftp(null, null, async (fs) =>
            remoteContextFiles(fs as SFTPWrapper),
          )) as typeof localContextFiles);
    const cancel = new AbortController();
    let reads = 0;
    const opts = {
      directory: input === 'local' ? root : '/workspace/source',
      dockerfile: 'Dockerfile',
      reference: 'fixture:run',
      secrets: ['private-value'],
      log: () => {},
    };
    const run = (lines: string[], during?: () => void) =>
      buildDockerImage(
        {
          signal: cancel.signal,
          stream: async (_path: string, _method: string, body: Readable) => {
            await readBytes(body);
            during?.();
            cancel.signal.throwIfAborted();
            return Readable.from(lines.map((l) => Buffer.from(l + '\n')));
          },
          json: async () => {
            reads++;
            return { Id: id };
          },
        } as unknown as DockerEngine,
        files,
        opts,
      );
    await assert.rejects(run(['{"errorDetail":{"message":"private-value"}}']), /REDACTED/);
    assert.equal(reads, 0);
    await assert.rejects(run(['{"stream":"EOF"}']), /镜像 ID/);
    assert.equal((await run([JSON.stringify({ aux: { ID: id } })])).Id, id);
    await assert.rejects(
      run([], () => cancel.abort()),
      /abort/i,
    );
  }
});
test('Compose preflight reports unsupported fields and dependency cycles before Engine writes', () => {
  assert.throws(
    () => composePlan('services: {web: {image: busybox, privileged: true}}', 'project', {}),
    /services.web.privileged/,
  );
  assert.throws(
    () =>
      composePlan(
        'services: {a: {image: a, depends_on: [b]}, b: {image: b, depends_on: [a]}}',
        'project',
        {},
      ),
    /depends_on/,
  );
  assert.throws(
    () => composePlan('services: {a: {image: a, networks: [unknown]}}', 'project', {}),
    /networks.unknown/,
  );
  const p = composePlan(
    'services:\n  a:\n    image: "${IMAGE:?missing}"\n    command: \'echo "two words"\'\n    environment: {LITERAL: "$$HOME"}',
    'p',
    { IMAGE: 'demo:run' },
  );
  assert.equal(p.services[0].image, 'demo:run');
  assert.deepEqual(p.services[0].spec.Cmd, ['echo', 'two words']);
  assert.deepEqual(p.services[0].spec.Env, ['LITERAL=$HOME']);
});

test('Compose preserves anonymous volume declarations and identifies restricted graph fields', async () => {
  const { assertGraphCompose } = await import('../modules/pipelines/graph-compose.js');
  const template = 'services: { db: { image: "$VEYOPS_IMAGE", volumes: ["/state"] } }';
  assert.doesNotThrow(() => assertGraphCompose(template));
  const { services } = composePlan(template, 'demo', { VEYOPS_IMAGE: 'busybox' });
  assert.deepEqual((services[0].spec.HostConfig as { Mounts: unknown[] }).Mounts, [
    { Type: 'volume', Target: '/state', ReadOnly: false },
  ]);
  assert.throws(
    () => assertGraphCompose('services: { db: { image: "$VEYOPS_IMAGE", privileged: true } }'),
    /services.db.privileged/,
  );
});

test(
  'live Engine builds an image, deploys dependencies and restores original containers and volume after an unhealthy update',
  { skip: !process.env.TEST_DOCKER_SOCKET || !process.env.TEST_DOCKER_IMAGE },
  async (t) => {
    const root = await mkdtemp(join(tmpdir(), 'veyops-engine-flow-'));
    const project = 'veyops-' + randomUUID().slice(0, 12),
      ref = project + ':run',
      base = process.env.TEST_DOCKER_IMAGE!;
    t.after(() => rm(root, { recursive: true, force: true }));
    await writeFile(join(root, 'Dockerfile'), 'FROM ' + base + '\nCOPY payload /payload\n');
    await writeFile(join(root, 'payload'), 'fixture');
    const signal = AbortSignal.timeout(200000);
    const keyFile = process.env.TEST_ENGINE_SSH_KEY;
    const ssh = keyFile
      ? new SshService({
          decrypt: async () => ({ privateKey: await readFile(keyFile, 'utf8') }),
        } as never)
      : undefined;
    const target = {
      id: 'fixture',
      name: 'fixture',
      credentialId: 'fixture',
      credentialNonce: 'fixture-revision',
      host: '127.0.0.1',
      username: process.env.USER!,
      port: Number(process.env.TEST_ENGINE_SSH_PORT),
      hostKeyFingerprint: process.env.TEST_ENGINE_SSH_FINGERPRINT!,
      dockerSocketPath: process.env.TEST_DOCKER_SOCKET!,
    };
    const connect = <T>(fn: (engine: DockerEngine) => Promise<T>) =>
      ssh
        ? ssh.withDocker(target, { timeout: 200, signal }, fn)
        : withLocalEngine(target.dockerSocketPath, signal, fn);
    let builtId: string | undefined;
    t.after(() =>
      withLocalEngine(
        process.env.TEST_DOCKER_SOCKET!,
        AbortSignal.timeout(30000),
        async (engine) => {
          const api = new DockerResources(engine);
          const rows = await api.containers<{ Id: string }[]>(
            new URLSearchParams({
              all: '1',
              filters: JSON.stringify({ label: ['com.docker.compose.project=' + project] }),
            }),
          );
          for (const c of rows)
            await readBytes(await engine.stream('/containers/' + c.Id + '?force=1&v=0', 'DELETE'));
          for (const path of ['/networks/' + project + '_default', '/volumes/' + project + '_data'])
            await readBytes(await engine.stream(path, 'DELETE')).catch(() => undefined);
          if (builtId) await removeImage(engine, builtId);
        },
      ),
    );
    const settings = {
      directory: root,
      dockerfile: 'Dockerfile',
      reference: ref,
      log: () => {},
      secrets: [],
    };
    await connect(async (e) => {
      if (!(await inspectImage(e, base))) await new DockerResources(e).pull(base, 'e30');
      const build = () =>
        ssh
          ? ssh.withSftp(target, { timeout: 200, signal }, (fs) =>
              buildDockerImage(e, remoteContextFiles(fs), settings),
            )
          : buildDockerImage(e, localContextFiles, settings);
      builtId = (await build()).Id;
      await writeFile(join(root, 'Dockerfile'), 'NOT_AN_INSTRUCTION fail\n');
      await assert.rejects(build());
    });
    const text =
      'volumes: {data: {}}\nservices:\n  db:\n    image: ${IMAGE}\n    volumes: [data:/state]\n    command: [sh, -c, "echo persisted > /state/marker && sleep 300"]\n    healthcheck: {test: [CMD, test, -s, /state/marker], interval: 1s, timeout: 1s, retries: 2}\n  web:\n    image: ${IMAGE}\n    command: [sleep, "300"]\n    depends_on: {db: {condition: service_healthy}}';
    const plan = composePlan(text, project, { IMAGE: ref });
    const [host, pins] = await connect(
      async (e) =>
        [
          (await new DockerResources(e).info()).ID,
          await pinComposeImages(e, plan, { [ref]: builtId }),
        ] as const,
    );
    const binary = process.env.VEYOPS_RELEASE_GO_BINARY;
    const apply = (p: typeof plan) =>
      ssh && binary
        ? ssh.withReleaseTarget(target, { timeout: 120, signal }, (access, deadline) =>
            releaseWorker(
              'compose',
              { ...access, binding: { plan: p, pins, engineID: host } },
              deadline,
            ),
          )
        : applyCompose(p, pins, host, connect, () => {});
    const ids = () =>
      connect(async (e) =>
        Promise.all(
          ['db', 'web'].map(
            async (s) =>
              (await new DockerResources(e).byName<{ Id: string }>(project + '-' + s + '-1'))!.Id,
          ),
        ),
      );
    await apply(plan);
    const original = await ids();
    await apply(plan);
    assert.deepEqual(await ids(), original);
    const broken = composePlan(
      text
        .replace(
          'echo persisted > /state/marker && sleep 300',
          'test -s /state/marker && sleep 300',
        )
        .replace(
          'command: [sleep, "300"]',
          'command: [sh, -c, "exit 23"]\n    healthcheck: {test: [CMD, "false"], interval: 1s, retries: 1}',
        ),
      project,
      { IMAGE: ref },
    );
    await assert.rejects(apply(broken));
    assert.deepEqual(await ids(), original);
    if (ssh && binary) {
      const observed = await targetRuntimeEvidence(
        ssh,
        target,
        20,
        signal,
        project,
        false,
        [builtId!],
        host,
      );
      assert.ok(observed);
      assert.deepEqual(observed.replicas.map((r) => r.service).sort(), ['db', 'web']);
      assert.ok(observed.replicas.every((r) => r.imageId === builtId));
      const dir = join(root, 'file-release'),
        owner = [randomUUID(), randomUUID(), randomUUID()].join(':');
      const v1 = randomUUID(),
        v2 = randomUUID();
      for (const v of [v1, v2]) await mkdir(join(dir, 'releases', v), { recursive: true });
      await writeFile(join(dir, '.veyops-managed'), owner);
      const activate = (version: string, previous: string | null) =>
        activateGoRelease(binary, ssh, target, dir, owner, version, previous, signal);
      const observedFile = () =>
        ssh.withReleaseTarget(target, { timeout: 20, signal }, (access, deadline) =>
          releaseWorker<string>(
            'file-version',
            { ...access, file: { root: dir, owner } },
            deadline,
          ),
        );
      await activate(v1, null);
      await activate(v2, v1);
      assert.equal(await observedFile(), v2);
      await assert.rejects(activate(v1, v1));
      assert.equal(await observedFile(), v2);
      await activate(v1, v2);
      assert.equal(await observedFile(), v1);
    }
    await connect(async (e) => {
      for (const id of original)
        assert.equal((await new DockerResources(e).container(id)).State.Status, 'running');
      const unpack = extract();
      let marker = '';
      unpack.on('entry', (header, stream, next) => {
        stream.on('data', (chunk) => {
          if (header.name === 'marker') marker += chunk.toString();
        });
        stream.once('end', next);
      });
      await pipeline(
        await e.stream('/containers/' + original[0] + '/archive?path=/state/marker'),
        unpack,
      );
      assert.equal(marker.trim(), 'persisted');
    });
  },
);
