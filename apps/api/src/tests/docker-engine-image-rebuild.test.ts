import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, mkdir, rm, writeFile, utimes } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { Readable } from 'node:stream';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { Test } from '@nestjs/testing';
import { prepareBuild } from '../infrastructure/docker/prepare-build';
import { buildPreparedImage } from '../infrastructure/docker/build-image';
import { EngineError, readBytes, withLocalEngine } from '../infrastructure/docker/engine';
import { inspectImage, tagImage, removeImage } from '../infrastructure/docker/images';

test('preview checks literal Dockerfile inputs after ignores and binds stable tar bytes', async (t) => {
  const temp = await mkdtemp(join(tmpdir(), 'rebuild-input-'));
  t.after(() => rm(temp, { recursive: true, force: true }));
  const root = join(temp, 'source');
  await mkdir(root);
  await writeFile(
    join(root, 'Dockerfile'),
    'FROM scratch\nCOPY ["out/result", "/app"]\nCOPY --from=stage /unrelated /file\n',
  );
  await mkdir(join(root, 'out'));
  await writeFile(join(root, 'out/result'), 'one');
  const prepare = (id: string) =>
    prepareBuild(root, 'Dockerfile', join(temp, id), new AbortController().signal);
  const a = await prepare('a');
  await utimes(join(root, 'Dockerfile'), new Date(), new Date());
  assert.equal(a.tarDigest, (await prepare('b')).tarDigest);
  await writeFile(join(root, 'out/result'), 'two');
  const c = await prepare('c');
  assert.notEqual(c.sourceDigest, a.sourceDigest);
  assert.notEqual(c.tarDigest, a.tarDigest);
  await writeFile(join(root, '.dockerignore'), 'out/\n');
  await assert.rejects(prepare('d'), /缺少.*out\/result/);
});

test('project rebuild pins commits, validates missing inputs, submits once and records both generations without deploying', async (t) => {
  const directory = await mkdtemp(join(tmpdir(), 'rebuild-api-'));
  Object.assign(process.env, {
    DATA_DIR: directory,
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(directory, 'test.db'),
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: 'rebuild-test-fixture',
    WORKER_ENABLED: 'false',
  });
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { ImageRebuilds } = await import('../modules/image-rebuilds/rebuilds.service.js');
  const { RebuildOrigins } = await import('../modules/image-rebuilds/rebuild-origin.service.js');
  const { ArtifactsService } = await import('../modules/artifacts/artifacts.service.js');
  const { SshService } = await import('../infrastructure/ssh/ssh.service.js');
  const { RepositoryMetadataService } =
    await import('../modules/projects/repository-metadata.service.js');
  const { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js');
  const old = 'sha256:' + 'a'.repeat(64),
    built = 'sha256:' + 'b'.repeat(64),
    repoDigest = 'demo@sha256:' + 'c'.repeat(64);
  const first = '1'.repeat(40),
    newHead = '2'.repeat(40),
    repositoryId = randomUUID(),
    serverId = randomUUID(),
    project = randomUUID(),
    definitionId = randomUUID();
  const ids = new Map<string, string>([
    [old, old],
    ['demo:latest', old],
  ]);
  const receipts: string[] = [],
    writes: string[] = [];
  let externalArchitecture = 'amd64';
  const engine = {
    signal: new AbortController().signal,
    json: async (path: string) => {
      if (path === '/version') return { Os: 'linux', Arch: 'amd64' };
      if (path === '/info') return { ID: 'rebuild-daemon' };
      const ref = decodeURIComponent(path.replace(/^\/images\//, '').replace(/\/json$/, ''));
      if (!ids.has(ref)) throw new EngineError(404);
      return {
        Id: ids.get(ref),
        Os: 'linux',
        Architecture: ref === old ? externalArchitecture : 'amd64',
        RepoDigests: [repoDigest],
      };
    },
    stream: async (path: string, method: string, body: Readable) => {
      assert.equal(method, 'POST');
      assert.ok(path.startsWith('/build?'));
      writes.push(path);
      await readBytes(body);
      const ref = new URLSearchParams(path.split('?')[1]).get('t')!;
      assert.ok(!ids.has(ref));
      ids.set(ref, built);
      return Readable.from([Buffer.from(JSON.stringify({ aux: { ID: built } }) + '\n')]);
    },
  };
  let available = true;
  let head = first;
  let contents = 'fixture';
  const git = {
    planGraphCheckout: async (
      _project: string,
      input: { mode: string; commitSha?: string; branch?: string },
    ) => {
      if (!available) throw Error('仓库凭据不可用');
      return {
        repositoryId,
        commitSha: input.mode === 'COMMIT' ? input.commitSha : head,
        fullClone: false,
        ref: input.branch,
        access: { clone_url: 'https://git.example.test/demo.git', credential_id: null },
      };
    },
    checkoutGraphSource: async (
      _project: string,
      pin: { commitSha: string },
      _signal: AbortSignal,
      destination: string,
    ) => {
      if (!available) throw Error('仓库凭据不可用');
      receipts.push(pin.commitSha);
      await mkdir(destination, { recursive: true });
      await writeFile(join(destination, 'Dockerfile'), 'FROM scratch\nCOPY payload /app\n');
      await writeFile(join(destination, 'payload'), contents + pin.commitSha);
    },
  };
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue({
      withDocker: async (_t: unknown, _o: unknown, fn: (e: unknown) => unknown) => fn(engine),
    })
    .overrideProvider(RepositoryMetadataService)
    .useValue(git)
    .compile();
  const app = module.createNestApplication({ logger: false });
  t.after(async () => {
    await app.close();
    await rm(directory, { recursive: true, force: true });
  });
  await app.init();
  const db = app.get(DatabaseService).db,
    service = app.get(ImageRebuilds),
    origins = app.get(RebuildOrigins),
    worker = app.get(TaskWorkerService),
    artifacts = app.get(ArtifactsService);
  const user = (await db.selectFrom('users').select('id').executeTakeFirstOrThrow()).id;
  const now = Date.now(),
    dates = { created_at: now, updated_at: now },
    cred = randomUUID();
  await db
    .insertInto('projects')
    .values({ id: project, name: 'Demo', slug: 'rebuild-demo', created_by: user, ...dates })
    .execute();
  await db
    .insertInto('credentials')
    .values({
      id: cred,
      name: 'Server',
      type: 'SSH_PASSWORD',
      ciphertext: 'x',
      nonce: 'n',
      auth_tag: 'x',
      created_by: user,
      ...dates,
    })
    .execute();
  await db
    .insertInto('servers')
    .values({
      id: serverId,
      name: 'Target',
      host: 'test.local',
      username: 'runner',
      credential_id: cred,
      host_key_fingerprint: 'fixture-key',
      ...dates,
    })
    .execute();
  await db
    .insertInto('repositories')
    .values({
      id: repositoryId,
      name: 'Demo',
      clone_url: 'https://git.example.test/demo.git',
      project_id: project,
      ...dates,
    })
    .execute();
  await db
    .insertInto('project_artifact_definitions')
    .values({
      id: definitionId,
      project_id: project,
      slug: 'demo',
      name: 'Demo',
      kind: 'DOCKER_IMAGE',
      description: '',
      ...dates,
    })
    .execute();
  const external = { serverId, imageId: old, definitionId };
  await assert.rejects(service.preview(project, external, user), /缺少构建来源/);
  externalArchitecture = 'arm64';
  await assert.rejects(
    service.preview(project, { ...external, repositoryId, revision: first }, user),
    /平台不匹配/,
  );
  externalArchitecture = 'amd64';
  const manual = await service.preview(
    project,
    { ...external, repositoryId, revision: 'main', revisionType: 'BRANCH' },
    user,
  );
  assert.equal(manual.sources[0].commitSha, first);
  head = newHead;
  ids.set('demo:latest', built);
  await assert.rejects(service.submit(project, manual.id, randomUUID()), /本人/);
  const submitted = await service.submit(project, manual.id, user);
  assert.deepEqual(await service.submit(project, manual.id, user), submitted);
  async function finish(id: string, status: string) {
    await worker.tick();
    for (let i = 0; i < 150; i++) {
      const task = await db
        .selectFrom('tasks')
        .select(['status', 'error_summary'])
        .where('id', '=', id)
        .executeTakeFirstOrThrow();
      if (!['PENDING', 'RUNNING'].includes(task.status)) {
        assert.equal(task.status, status, task.error_summary ?? 'task status');
        return;
      }
      await delay(20);
    }
    assert.fail('worker did not finish');
  }
  await finish(submitted.taskId, 'SUCCESS');
  const result = await db
    .selectFrom('artifacts')
    .selectAll()
    .where('pipeline_run_id', '=', manual.runId)
    .executeTakeFirstOrThrow();
  assert.equal(result.rebuilt_from_image_id, old);
  assert.equal(result.source_commit, first);
  assert.equal(result.built_image_id, built);
  assert.deepEqual(receipts, [first, first]);
  assert.equal(ids.get('demo:latest'), built);
  assert.equal((await artifacts.detail(result.id)).instances[0].namedInputAvailable, true);
  const externalHistory = await origins.fromServerImage(project, serverId, old);
  assert.equal(externalHistory[0]?.id, result.id);
  await assert.rejects(origins.history(randomUUID(), result.id));
  const expired = await service.preview(project, { artifactId: result.id }, user);
  await db
    .updateTable('image_rebuild_previews')
    .set({ expires_at: now - 1 })
    .where('id', '=', expired.id)
    .execute();
  await assert.rejects(service.submit(project, expired.id, user), /过期/);
  const fixed = await service.preview(project, { artifactId: result.id }, user);
  assert.equal(fixed.sources[0].commitSha, first);
  assert.notEqual(fixed.reference, manual.reference);
  const child = await service.submit(project, fixed.id, user);
  await finish(child.taskId, 'SUCCESS');
  const history = await origins.history(project, result.id);
  assert.deepEqual(history.repoDigests, [repoDigest]);
  assert.equal(history.results.length, 1);
  assert.equal(
    (await origins.history(project, history.results[0].id)).parent.artifactId,
    result.id,
  );
  const moved = await service.preview(
    project,
    { artifactId: result.id, revision: 'main', revisionType: 'BRANCH' },
    user,
  );
  assert.equal(moved.sources[0].commitSha, newHead);
  await assert.rejects(
    service.preview(
      project,
      { artifactId: result.id, mode: 'WORKSPACE', workspaceId: randomUUID() },
      user,
    ),
  );
  available = false;
  await assert.rejects(service.preview(project, { artifactId: result.id }, user), /凭据/);
  available = true;
  const stale = await service.submit(project, moved.id, user);
  contents = 'changed';
  await finish(stale.taskId, 'FAILED');
  assert.equal(writes.length, 2);
  assert.equal((await db.selectFrom('deployment_records').select('id').execute()).length, 0);
});

test(
  'live Engine rebuild retains the moved business tag and the original container image',
  { skip: !process.env.TEST_DOCKER_SOCKET || !process.env.TEST_DOCKER_IMAGE },
  async (t) => {
    const temp = await mkdtemp(join(tmpdir(), 'rebuild-live-'));
    t.after(() => rm(temp, { recursive: true, force: true }));
    const root = join(temp, 'src');
    await mkdir(root);
    const base = process.env.TEST_DOCKER_IMAGE!;
    await writeFile(join(root, 'Dockerfile'), 'FROM ' + base + '\nCOPY payload /payload\n');
    await writeFile(join(root, 'payload'), 'old');
    const signal = AbortSignal.timeout(120000),
      recipe = await prepareBuild(root, 'Dockerfile', join(temp, 'old.tar'), signal);
    const prefix = 'veyops-test-' + randomUUID(),
      oldRef = prefix + ':latest',
      fresh = prefix + ':rebuild';
    await withLocalEngine(process.env.TEST_DOCKER_SOCKET!, signal, async (e) => {
      const opts = {
        directory: root,
        dockerfile: 'Dockerfile',
        reference: oldRef,
        log: () => {},
        secrets: [],
      };
      const old = await buildPreparedImage(e, recipe, opts);
      let container: string | undefined;
      try {
        const { DockerResources } = await import('../infrastructure/docker/resources.js');
        const resources = new DockerResources(e);
        container = await resources.create(prefix, { Image: old.Id, Cmd: ['sleep', '120'] });
        await readBytes(await e.stream('/containers/' + container + '/start', 'POST'));
        const baseImage = await inspectImage(e, base);
        assert.ok(baseImage);
        await tagImage(e, baseImage.Id, oldRef);
        const rebuilt = await buildPreparedImage(e, recipe, { ...opts, reference: fresh });
        assert.equal((await inspectImage(e, fresh))?.Id, rebuilt.Id);
        assert.equal((await inspectImage(e, oldRef))?.Id, baseImage.Id);
        const state = await resources.container<{ Image: string; State: { Running: boolean } }>(
          container!,
        );
        assert.equal(state.Image, old.Id);
        assert.equal(state.State?.Running, true);
      } finally {
        if (container)
          await readBytes(await e.stream('/containers/' + container + '?force=1', 'DELETE'));
        for (const ref of [fresh, oldRef])
          if (await inspectImage(e, ref)) await removeImage(e, ref);
      }
    });
  },
);
