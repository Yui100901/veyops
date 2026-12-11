import { dockerSaveFixture } from './helpers/docker-save-fixture';
import { gzipSync } from 'node:zlib';
import { Writable, Readable } from 'node:stream';
import { EngineError } from '../infrastructure/docker/engine';
import 'reflect-metadata';
import assert from 'node:assert/strict';
import { createHash, randomUUID } from 'node:crypto';
import { readFile, writeFile } from 'node:fs/promises';
import test from 'node:test';
import type { SshOptions, SshService, SshTarget } from '../infrastructure/ssh/ssh.service';
import {
  ArtifactPhysicalService,
  type ArtifactPhysical,
} from '../modules/artifacts/artifact-physical.service';
import type { CredentialsService } from '../modules/credentials/credentials.service';
import type { RegistriesService } from '../modules/registries/registries.service';
import type { ServersService } from '../modules/servers/servers.service';

const registry = {
  id: 'registry',
  registryUrl: 'registry.example:5000',
  credentialId: 'credential',
};
const digest = 'sha256:' + 'f'.repeat(64);
const { imageId, archive: tar } = dockerSaveFixture();
const platform = 'linux/amd64';
const reference = 'web:run-example';
const mirrorReference = `${registry.registryUrl}/example/web@${digest}`;
const expected = `${imageId} ${platform}`;
const archive = gzipSync(tar, { level: 1 });
const archiveHash = createHash('sha256').update(archive).digest('hex');

function sshTarget(id: string): SshTarget {
  return {
    id,
    name: id,
    host: id,
    port: 22,
    username: 'tester',
    credentialId: 'ssh',
    hostKeyFingerprint: 'signed-' + id,
  };
}

const source = sshTarget('source');
const target = sshTarget('target');
const physical: ArtifactPhysical = {
  kind: 'DOCKER_IMAGE',
  location: 'DOCKER_ENGINE',
  owner: 'EXTERNAL',
  serverId: source.id,
  hostKeyFingerprint: source.hostKeyFingerprint!,
  engineId: 'source-engine',
  imageReference: reference,
  imageId,
  platform,
};
const published: ArtifactPhysical = {
  ...physical,
  publishedImage: {
    registryId: registry.id,
    registryUrl: registry.registryUrl,
    reference: mirrorReference,
    digest,
  },
};

function client(
  options: {
    blockedRegistry?: boolean;
    corruptArchive?: boolean;
    directLink?: boolean;
    editRegistry?: boolean;
    onPull?: () => void;
    missingSource?: boolean;
    sourceTagId?: string;
    cachedTarget?: string;
  } = {},
) {
  const steps: string[] = [];
  let stage = 0;
  let finishReceiving: (() => void) | undefined;
  const refs = new Map<string, string>();
  const ssh = {
    async withDocker(
      server: SshTarget,
      opts: SshOptions,
      run: (engine: unknown) => Promise<unknown>,
    ) {
      return run({
        signal: opts.signal ?? new AbortController().signal,
        json: async (path: string) => {
          if (path === '/version') return { Os: 'linux', Arch: 'amd64' };
          if (path === '/info') return { ID: server.id + '-engine' };
          const ref = decodeURIComponent(path.slice('/images/'.length, -'/json'.length));
          const id =
            refs.get(server.id + ref) ??
            (server.id === source.id && ref === reference ? options.sourceTagId : undefined) ??
            (server.id === source.id && !options.missingSource && [imageId, reference].includes(ref)
              ? imageId
              : server.id === target.id && ref === reference
                ? options.cachedTarget?.split(' ')[0]
                : undefined);
          if (!id) throw new EngineError(404);
          return { Id: id, Os: 'linux', Architecture: 'amd64' };
        },
        stream: async (
          path: string,
          _method: string,
          _body: unknown,
          headers: Record<string, string>,
        ) => {
          const url = new URL('http://fixture' + path);
          if (url.pathname.endsWith('/get')) {
            assert.equal(decodeURIComponent(url.pathname), '/images/' + imageId + '/get');
            steps.push('save:' + server.id);
            return Readable.from([tar]);
          }
          if (url.pathname === '/images/load') {
            const { readBytes } = await import('../infrastructure/docker/engine.js');
            const uploaded = await readBytes(_body as Readable);
            assert.ok(uploaded.includes(Buffer.from('"RepoTags":[]')));
            assert.ok(!uploaded.includes(Buffer.from('example/app:v1')));
            steps.push('load:' + server.id);
            refs.set(server.id + imageId, imageId);
            return Readable.from([]);
          }
          if (url.pathname.endsWith('/tag')) {
            refs.set(
              server.id + url.searchParams.get('repo') + ':' + url.searchParams.get('tag'),
              imageId,
            );
            return Readable.from([]);
          }
          assert.deepEqual(
            JSON.parse(Buffer.from(headers['X-Registry-Auth']!, 'base64url').toString()),
            { username: 'build-user', password: 'secr3t', serveraddress: registry.registryUrl },
          );
          if (url.pathname.endsWith('/push')) {
            assert.match(url.searchParams.get('tag') ?? '', /^run-example-[0-9a-f]{12}$/);
            steps.push('push:' + server.id);
            return Readable.from([Buffer.from(JSON.stringify({ aux: { Digest: digest } }))]);
          }
          assert.equal(url.searchParams.get('fromImage'), mirrorReference);
          steps.push('pull:' + server.id);
          options.onPull?.();
          opts.signal?.throwIfAborted();
          if (options.blockedRegistry) throw Error('registry unavailable');
          refs.set(server.id + imageId, imageId);
          refs.set(server.id + mirrorReference, imageId);
          return Readable.from([]);
        },
      });
    },
    async writeFileStream(
      _: unknown,
      _path: string,
      _options: unknown,
      write: (dest: Writable) => Promise<void>,
    ) {
      const chunks: Buffer[] = [];
      await write(
        new Writable({
          write(chunk, _encoding, cb) {
            chunks.push(Buffer.from(chunk));
            cb();
          },
        }),
      );
      assert.deepEqual(Buffer.concat(chunks), archive);
    },
    async readFileStream(
      _: unknown,
      _path: string,
      _options: unknown,
      read: (src: Readable) => Promise<void>,
    ) {
      await read(Readable.from([archive]));
    },
    async execute(server: SshTarget, command: string, opts: SshOptions) {
      const respond = (stdout = '', stderr = '', exitCode = 0) => {
        opts.onData?.(stdout, 'stdout');
        opts.onData?.(stderr, 'stderr');
        return { exitCode };
      };
      assert(!command.includes('secr3t'));
      if (command.includes('rm -rf')) {
        steps.push('cleanup:' + server.id);
        return respond();
      }
      if (command.includes('.image-XXXXXXXX'))
        return respond(`/home/${server.id}/.veyops/artifacts/.image-0000000${++stage}\n`);
      if (command.includes('command -v node')) {
        steps.push('direct-probe');
        if (options.directLink) {
          const folder = /\/home\/target\/\.veyops\/artifacts\/\.image-[0-9]{8}/.exec(command)?.[0];
          assert(folder);
          return respond(`${folder}/.arrival-12345678\n`);
        }
        return respond('', 'node unavailable', 1);
      }
      if (command.includes(' -- receive ')) {
        steps.push('receive:' + server.id);
        opts.onData?.('READY:15555\n', 'stdout');
        await new Promise<void>((resolve) => {
          finishReceiving = resolve;
        });
        return respond();
      }
      if (command.includes(' -- send ')) {
        steps.push('send:' + server.id);
        assert(finishReceiving);
        finishReceiving();
        return respond();
      }
      if (command.includes('ln -T --')) {
        steps.push('publish:' + server.id);
        assert(command.includes(archiveHash));
        return respond();
      }
      if (command.includes('rm -f --')) return respond();
      if (command.includes('sha256sum')) {
        assert.ok(command.includes(archiveHash));
        return respond();
      }
      assert(
        command.includes('目标') || command.includes('realpath'),
        'unexpected command: ' + command,
      );
      return respond();
    },
    async uploadContent(server: SshTarget, content: string, path: string, opts: { mode: number }) {
      assert.equal(opts.mode, 0o600);
      if (path.endsWith('receive.json') || path.endsWith('.direct-send.json')) {
        assert(options.directLink);
        assert.match(JSON.parse(content).key, /^[a-f0-9]{64}$/);
        return;
      }
      steps.push('config:' + server.id);
      assert(path.endsWith('/config.json'));
      assert.deepEqual(JSON.parse(content), {
        auths: {
          [registry.registryUrl]: { auth: Buffer.from('build-user:secr3t').toString('base64') },
        },
      });
    },
    async download(server: SshTarget, _remote: string, local: string) {
      steps.push('download:' + server.id);
      await writeFile(local, options.corruptArchive ? 'tampered' : archive);
    },
    async upload(server: SshTarget, local: string) {
      steps.push('upload:' + server.id);
      assert.deepEqual(await readFile(local), archive);
    },
  } as unknown as SshService;
  const servers = {
    async get(id: string) {
      assert.equal(id, source.id);
      steps.push('lookup:' + id);
      return source;
    },
  } as unknown as ServersService;
  const credentials = {
    async decrypt() {
      return { username: 'build-user', password: 'secr3t' };
    },
  } as unknown as CredentialsService;
  const registries = {
    async get() {
      return {
        ...registry,
        registryUrl: options.editRegistry ? 'changed.example:5000' : registry.registryUrl,
      };
    },
  } as unknown as RegistriesService;
  return {
    steps,
    registries,
    app: new ArtifactPhysicalService(ssh, servers, null!, credentials, registries),
  };
}

test('registration pushes a run-specific tag and retains both the build engine and the fixed registry digest', async () => {
  const { app, steps } = client();
  const result = await app.pushFlowImage(physical, source, {
    registryId: registry.id,
    registryUrl: registry.registryUrl,
    repository: 'example/web',
    tag: 'run-example',
  });
  assert.deepEqual(result, published);
  assert.deepEqual(steps, ['push:source']);
});

test('another server pulls the fixed registry digest without needing the original build server', async () => {
  const { app, steps } = client();
  assert.deepEqual(await app.materializeFlowImage(published, target), {
    reference,
    mode: 'REGISTRY',
  });
  assert.deepEqual(steps, ['pull:target']);
});

test('a registry or direct network failure falls back to a checksummed SSH relay archive', async () => {
  const { app, steps } = client({ blockedRegistry: true });
  assert.deepEqual(await app.materializeFlowImage(published, target), { reference, mode: 'RELAY' });
  assert.deepEqual(steps, [
    'pull:target',
    'lookup:source',
    'save:source',
    'direct-probe',
    'download:source',
    'upload:target',
    'load:target',
    'cleanup:target',
    'cleanup:source',
  ]);
});

test('an unpublished image is exported by ID and sent directly when the servers can connect', async () => {
  const { app, steps } = client({ directLink: true });
  assert.deepEqual(await app.materializeFlowImage(physical, target), { reference, mode: 'DIRECT' });
  assert.deepEqual(steps, [
    'lookup:source',
    'save:source',
    'direct-probe',
    'receive:target',
    'send:source',
    'publish:target',
    'load:target',
    'cleanup:target',
    'cleanup:source',
  ]);
});

test('registry address changes do not leak credentials and corrupt archives never reach Docker', async () => {
  const { app, steps } = client({ editRegistry: true, corruptArchive: true });
  await assert.rejects(app.materializeFlowImage(published, target), /归档校验失败/);
  assert.deepEqual(steps, [
    'lookup:source',
    'save:source',
    'direct-probe',
    'download:source',
    'cleanup:target',
    'cleanup:source',
  ]);
});

test('a same-server unpublished artifact uses its verified build image and never opens a transfer', async () => {
  const { app, steps } = client();
  assert.deepEqual(await app.materializeFlowImage(physical, source), {
    reference,
    mode: 'SAME_SERVER',
  });
  assert.deepEqual(steps, []);
});

test('source deletion can use a matching target cache, but a different image under the same tag blocks deployment', async () => {
  const { app } = client({ missingSource: true, cachedTarget: expected });
  assert.equal((await app.verifyFlowImage(physical)).status, 'MISSING');
  assert.ok(await app.verifyCachedFlowImage(physical, target));
  assert.deepEqual(await app.materializeFlowImage(physical, target), { reference, mode: 'CACHED' });
  const changed = client({
    missingSource: true,
    cachedTarget: 'sha256:' + 'b'.repeat(64) + ' ' + platform,
  }).app;
  assert.equal(await changed.verifyCachedFlowImage(physical, target), false);
  await assert.rejects(changed.materializeFlowImage(physical, target), /指向不同的镜像/);
});

test('a cancelled registry pull does not start an archive transfer', async () => {
  const controller = new AbortController();
  const { app, steps } = client({ blockedRegistry: true, onPull: () => controller.abort() });
  await assert.rejects(app.materializeFlowImage(published, target, controller.signal), {
    name: 'AbortError',
  });
  assert.deepEqual(steps, ['pull:target']);
});

test('queued image export rejects a replacement source daemon even when its tag and image ID match', async () => {
  const { steps, app } = client();
  await assert.rejects(
    app.withDockerImageArchive(
      source,
      reference,
      imageId,
      new AbortController().signal,
      async () => assert.fail('unexpected archive'),
      'original-daemon',
    ),
    /来源 Docker 引擎已变化/,
  );
  assert.ok(!steps.some((step) => step.startsWith('save:')));
});

test('retention rechecks the recorded daemon, shared tags and stopped containers under the image operation lock', async () => {
  const uuid = 'a'.repeat(36);
  const tag = 'veyops-build/' + uuid + ':' + 'b'.repeat(40) + '-' + uuid;
  for (const change of ['daemon', 'tag', 'container', 'none']) {
    let locked = false,
      removed = false;
    const ssh = {
      async execute(_server: SshTarget, _command: string, options: SshOptions) {
        assert.equal(options.handshake!.line, 'VEYOPS_IMAGE_LOCKED');
        locked = true;
        options.handshake!.onReady();
        await options.interactiveInput!(async () => {}, new AbortController().signal);
        locked = false;
        return { exitCode: 0 };
      },
      async withDocker(
        _server: SshTarget,
        opts: SshOptions & { singleConnection?: boolean },
        run: (engine: unknown) => Promise<unknown>,
      ) {
        if (locked) assert.equal(opts.singleConnection, true);
        return run({
          async json(path: string) {
            if (path === '/info')
              return { ID: locked && change === 'daemon' ? 'other' : physical.engineId };
            if (path.startsWith('/containers/'))
              return locked && change === 'container' ? [{ Id: 'stopped-container' }] : [];
            return {
              Id: imageId,
              Os: 'linux',
              Architecture: 'amd64',
              RepoTags: locked && change === 'tag' ? [tag, 'new:tag'] : [tag],
            };
          },
          async stream(path: string, method: string) {
            assert.ok(locked);
            assert.equal(method, 'DELETE');
            assert.equal(path, '/images/' + encodeURIComponent(imageId) + '?force=0&noprune=1');
            removed = true;
            return Readable.from([]);
          },
        });
      },
    };
    const app = new ArtifactPhysicalService(
      ssh as unknown as SshService,
      null!,
      null!,
      null!,
      null!,
    );
    const result = await app.remove({ ...physical, owner: 'MANAGED', imageReference: tag }, source);
    assert.equal(
      result.status,
      change === 'daemon' ? 'RETRY' : change === 'none' ? 'DELETED' : 'RETAINED',
      result.reason,
    );
    assert.equal(removed, change === 'none');
  }
});

test('historical inspection uses the saved image ID and deployment rechecks the selected tag', async () => {
  const { app } = client({ sourceTagId: 'sha256:' + 'b'.repeat(64) });
  assert.equal(
    (await app.verifyFlowImage(physical, source, undefined, 'imageId')).status,
    'AVAILABLE',
  );
  assert.equal((await app.verifyFlowImage(physical, source)).status, 'CHANGED');
  assert.equal(
    (await app.verifyFlowImage({ ...physical, engineId: 'other' }, source, undefined, 'imageId'))
      .status,
    'CHANGED',
  );
  assert.equal(
    (
      await app.verifyFlowImage(
        { ...physical, platform: 'linux/arm64' },
        source,
        undefined,
        'imageId',
      )
    ).status,
    'CHANGED',
  );
  assert.equal(
    (
      await client({
        missingSource: true,
        sourceTagId: 'sha256:' + 'b'.repeat(64),
      }).app.verifyFlowImage(physical, source, undefined, 'imageId')
    ).status,
    'MISSING',
  );
});

test('manual inspection of a missing Engine image never substitutes a published copy', async (t) => {
  const { app, registries } = client({ missingSource: true });
  const registryRead = t.mock.method(registries, 'get', () => {
    throw Error('registry lookup');
  });
  assert.equal(
    (await app.verifyFlowImage(published, source, undefined, 'imageId')).status,
    'MISSING',
  );
  assert.equal(registryRead.mock.callCount(), 0);
  await app.verifyFlowImage(published, source);
  assert.equal(registryRead.mock.callCount(), 1);
});

test('checking an artifact instance records the build identity after its tag is reassigned', async (t) => {
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = ':memory:';
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { ArtifactsService } = await import('../modules/artifacts/artifacts.service.js');
  const db = new DatabaseService();
  await db.onModuleInit();
  t.after(() => db.onApplicationShutdown());
  const liveID = process.env.VEYOPS_TEST_HISTORICAL_IMAGE_ID;
  const recorded: ArtifactPhysical = liveID
    ? {
        owner: 'EXTERNAL',
        kind: 'DOCKER_IMAGE',
        location: 'DOCKER_ENGINE',
        builderId: 'manager',
        imageReference: 'veyops-history-test:release',
        imageId: liveID,
        platform: process.env.VEYOPS_TEST_HISTORICAL_PLATFORM,
        engineId: process.env.VEYOPS_TEST_HISTORICAL_ENGINE,
      }
    : physical;
  const { app } = client({ sourceTagId: 'sha256:' + 'c'.repeat(64) });
  const artifacts = new ArtifactsService(db, app);
  const user = randomUUID(),
    project = randomUUID(),
    service = randomUUID(),
    id = randomUUID();
  const times = { created_at: Date.now(), updated_at: Date.now() };
  await db.db
    .insertInto('users')
    .values({ id: user, username: 'owner', password_hash: 'unused', ...times })
    .execute();
  await db.db
    .insertInto('projects')
    .values({ id: project, created_by: user, name: 'Build', slug: 'build', ...times })
    .execute();
  await db.db
    .insertInto('services')
    .values({ id: service, project_id: project, name: 'Orders', slug: 'orders', ...times })
    .execute();
  if (recorded.serverId)
    await db.db
      .insertInto('servers')
      .values({ id: recorded.serverId, name: 'builder', host: 'test', username: 'test', ...times })
      .execute();
  await db.db
    .insertInto('artifacts')
    .values({
      id,
      project_id: project,
      service_id: service,
      server_id: recorded.serverId,
      artifact_type: 'DOCKER_IMAGE',
      artifact_kind: 'DOCKER_IMAGE',
      storage_type: liveID ? 'LOCAL_IMAGE' : 'REMOTE_IMAGE',
      storage_key: recorded.imageReference!,
      image_digest: recorded.imageId,
      physical_json: JSON.stringify(recorded),
      created_at: times.created_at,
    })
    .execute();
  const result = await artifacts.checkInstances(id, [id], user);
  assert.equal(result.instances[0]?.verificationStatus, 'AVAILABLE');
  assert.equal((await artifacts.checkSelection(project, id, [])).status, 'CHANGED');
});
