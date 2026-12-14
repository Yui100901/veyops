import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, mkdir, rm, writeFile, utimes } from 'node:fs/promises';
import { join } from 'node:path';
import { tmpdir } from 'node:os';
import { Readable } from 'node:stream';
import test, { before, after, type TestContext } from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { execFileSync } from 'node:child_process';
import type { DockerEngine } from '../infrastructure/docker/engine';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { prepareBuild } from '../infrastructure/docker/prepare-build';
import { buildPreparedImage } from '../infrastructure/docker/build-image';
import { EngineError, readBytes, withLocalEngine } from '../infrastructure/docker/engine';
import { inspectImage, tagImage, removeImage } from '../infrastructure/docker/images';

const postgresTestUrl = process.env.VEYOPS_TEST_POSTGRES_URL;
// With no matching tests, Node can start teardown while async setup is still pending.
const dataDir = mkdtemp(join(tmpdir(), 'veyops-rebuild-suite-'));
before(async () => {
  process.env.DATA_DIR = await dataDir;
});
after(async () => rm(await dataDir, { recursive: true, force: true }));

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

async function checkRebuild(t: TestContext, databaseUrl?: string, live?: DockerEngine) {
  const directory = await mkdtemp(join(tmpdir(), 'rebuild-api-'));
  Object.assign(process.env, {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    ...(databaseUrl && { DATABASE_URL: databaseUrl }),
    DATABASE_PATH: join(directory, 'test.db'),
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: 'rebuild-test-fixture',
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
  });
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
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
  const liveRepo = join(directory, 'live-source');
  if (live) {
    await mkdir(liveRepo);
    await writeFile(
      join(liveRepo, 'Dockerfile'),
      'FROM ' +
        process.env.TEST_DOCKER_IMAGE +
        '\nARG CHANNEL=default\nLABEL org.veyops.test.channel="${CHANNEL}"\nCOPY payload /payload\n',
    );
    await writeFile(join(liveRepo, 'payload'), randomUUID());
    execFileSync('git', ['init', '-q', '-b', 'main', liveRepo]);
    execFileSync('git', ['-C', liveRepo, 'add', '.']);
    execFileSync('git', [
      '-C',
      liveRepo,
      '-c',
      'user.name=fixture',
      '-c',
      'user.email=ops@example.invalid',
      'commit',
      '-qm',
      'source',
    ]);
  }
  const first = live
      ? execFileSync('git', ['-C', liveRepo, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim()
      : '1'.repeat(40),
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
      if (live) {
        execFileSync('git', ['clone', '-q', '--no-local', '--', liveRepo, destination]);
        execFileSync('git', ['-C', destination, 'checkout', '-q', '--detach', pin.commitSha]);
        return;
      }
      receipts.push(pin.commitSha);
      await mkdir(destination, { recursive: true });
      await writeFile(join(destination, 'Dockerfile'), 'FROM scratch\nCOPY payload /app\n');
      await writeFile(join(destination, 'payload'), contents + pin.commitSha);
    },
  };
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue({
      withDocker: async (_t: unknown, _o: unknown, fn: (e: unknown) => unknown) =>
        fn(live ?? engine),
    })
    .overrideProvider(RepositoryMetadataService)
    .useValue(git)
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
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
  if (live) {
    const fixture = '../../../../tools/go-wave6/rebuild-registration.cjs';
    const { verifyLiveGraphRebuild } = await import(fixture);
    await verifyLiveGraphRebuild({
      app,
      db,
      engine: live,
      project,
      serverId,
      repositoryId,
      definitionId,
      user,
      sha: first,
      repo: liveRepo,
      temporary: directory,
    });
    return;
  }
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

  await t.test(
    'HTTP rebuild records argument references, confirms drift and rejects unavailable inputs before Engine writes',
    async () => {
      contents = 'fixture';
      const api = request.agent(app.getHttpServer());
      await api
        .post('/api/v1/auth/login')
        .send({ username: 'root', password: 'rebuild-test-fixture' })
        .expect(201);
      const projectUrl = '/api/v1/projects/' + project;
      const setsUrl = projectUrl + '/environment-sets';
      const rebuildUrl = projectUrl + '/image-rebuilds';
      const preview = (body: Record<string, unknown>) =>
        api.post(rebuildUrl + '/preview').send(body);
      const owner = await db
        .selectFrom('users')
        .select('password_hash')
        .where('id', '=', user)
        .executeTakeFirstOrThrow();
      await db
        .insertInto('users')
        .values({
          id: randomUUID(),
          username: 'rebuild-reader',
          password_hash: owner.password_hash,
          role: 'VIEWER',
          ...dates,
        })
        .execute();
      const readOnly = request.agent(app.getHttpServer());
      await readOnly
        .post('/api/v1/auth/login')
        .send({ username: 'rebuild-reader', password: 'rebuild-test-fixture' })
        .expect(201);
      await readOnly
        .post(rebuildUrl + '/preview')
        .send({ artifactId: result.id })
        .expect(403);
      const execute = (id: string, body: Record<string, unknown> = {}) =>
        api.post(rebuildUrl + '/' + id + '/execute').send(body);
      const initial = 'stable 1 & target=amd64';
      const updated = 'stable 2 + target=amd64';
      const secret = 'private-fixture-' + randomUUID();
      const key = 'RELEASE_CHANNEL';
      const variables = (value: string) => [
        { key, value },
        { key: 'HIDDEN_CHANNEL', isSecret: true, value: secret },
      ];
      const envSet = (
        await api
          .post(setsUrl)
          .send({ name: 'Release configuration', variables: variables(initial) })
          .expect(201)
      ).body.data;
      const input = { name: 'APP_CHANNEL', environmentSetId: envSet.id, key };
      const pin = { ...input, revision: envSet.revision };
      const origin = { artifactId: result.id };
      // Pre-feature artifacts can contain a recipe but no record of the original arguments.
      const oldRecipe = JSON.parse(result.image_build_recipe!);
      delete oldRecipe.buildArgs;
      await db
        .updateTable('artifacts')
        .set({ image_build_recipe: JSON.stringify(oldRecipe) })
        .where('id', '=', result.id)
        .execute();
      const legacy = (await preview(origin).expect(201)).body.data;
      assert.equal(legacy.buildArgsRecorded, false);
      assert.deepEqual(legacy.buildArgs, []);
      assert.deepEqual(legacy.buildArgChanges, []);
      assert.equal(new URLSearchParams(writes[0].split('?')[1]).has('buildargs'), false);

      const failCount = writes.length;
      for (const [candidate, status] of [
        [{ ...input, key: 'HIDDEN_CHANNEL' }, 409],
        [{ ...input, key: 'REMOVED_VARIABLE' }, 409],
        [{ ...input, environmentSetId: randomUUID() }, 409],
        [{ ...input, value: secret }, 400],
      ] as const) {
        const denied = await preview({ ...origin, buildArgs: [candidate] }).expect(status);
        assert.ok(!denied.text.includes(secret));
      }
      await preview({ ...origin, buildArgs: [input, input] }).expect(400);
      const foreign = (
        await api.post('/api/v1/projects').send({ name: 'Other', slug: 'other-args' }).expect(201)
      ).body.data;
      const otherSet = (
        await api
          .post('/api/v1/projects/' + foreign.id + '/environment-sets')
          .send({
            name: 'Other project only',
            variables: [{ key, value: 'another-project' }],
          })
          .expect(201)
      ).body.data;
      await preview({ ...origin, buildArgs: [{ ...input, environmentSetId: otherSet.id }] }).expect(
        409,
      );

      const firstPreview = (await preview({ ...origin, buildArgs: [input] }).expect(201)).body.data;
      assert.deepEqual(firstPreview.buildArgs, [pin]);
      assert.deepEqual(firstPreview.buildArgChanges, [{ name: input.name, kind: 'ADDED' }]);
      await execute(firstPreview.id).expect(409);
      assert.equal(writes.length, failCount);
      const firstJob = (await execute(firstPreview.id, { acceptBuildArgChanges: true }).expect(201))
        .body.data;
      await finish(firstJob.taskId, 'SUCCESS');
      const wireArgs = () =>
        JSON.parse(new URLSearchParams(writes.at(-1)!.split('?')[1]).get('buildargs')!);
      assert.deepEqual(wireArgs(), { APP_CHANNEL: initial });
      assert.equal(writes.length, failCount + 1);
      const instance = await db
        .selectFrom('artifacts')
        .selectAll()
        .where('pipeline_run_id', '=', firstPreview.runId)
        .executeTakeFirstOrThrow();
      assert.equal(instance.rebuilt_from_artifact_id, result.id);
      const recorded = (await api.get(rebuildUrl + '/artifacts/' + instance.id).expect(200)).body
        .data;
      assert.deepEqual(recorded.recipe.buildArgs, [pin]);
      const source = { artifactId: instance.id };
      const replay = (await preview(source).expect(201)).body.data;
      assert.equal(replay.buildArgsRecorded, true);
      assert.deepEqual(replay.buildArgChanges, []);
      const replayTask = (await execute(replay.id).expect(201)).body.data;
      await finish(replayTask.taskId, 'SUCCESS');
      assert.deepEqual(wireArgs(), { APP_CHANNEL: initial });

      const beforeChange = (await preview(source).expect(201)).body.data;
      const afterQueue = (await preview(source).expect(201)).body.data;
      const queued = (await execute(afterQueue.id).expect(201)).body.data;
      const revision = (
        await api
          .patch(setsUrl + '/' + envSet.id)
          .send({
            expectedRevision: envSet.revision,
            variables: variables(updated),
          })
          .expect(200)
      ).body.data.revision;
      const beforeStaleWorker = writes.length;
      await execute(beforeChange.id, { acceptBuildArgChanges: true }).expect(409);
      await finish(queued.taskId, 'FAILED');
      assert.equal(writes.length, beforeStaleWorker);

      const changed = (await preview(source).expect(201)).body.data;
      assert.deepEqual(changed.buildArgs, [{ ...input, revision }]);
      assert.deepEqual(changed.buildArgChanges, [{ name: input.name, kind: 'CHANGED' }]);
      await execute(changed.id).expect(409);
      const accepted = (await execute(changed.id, { acceptBuildArgChanges: true }).expect(201)).body
        .data;
      await finish(accepted.taskId, 'SUCCESS');
      assert.deepEqual(wireArgs(), { APP_CHANNEL: updated });
      const removed = (await preview({ ...source, buildArgs: [] }).expect(201)).body.data;
      assert.deepEqual(removed.buildArgChanges, [{ name: input.name, kind: 'REMOVED' }]);
      await execute(removed.id).expect(409);
      const defaults = (await execute(removed.id, { acceptBuildArgChanges: true }).expect(201)).body
        .data;
      await finish(defaults.taskId, 'SUCCESS');
      assert.equal(new URLSearchParams(writes.at(-1)!.split('?')[1]).has('buildargs'), false);

      await api
        .patch(setsUrl + '/' + envSet.id)
        .send({ expectedRevision: revision, variables: [] })
        .expect(200);
      const missing = await preview(source).expect(409);
      assert.match(missing.body.error.message, /APP_CHANNEL/);
      const saved = JSON.stringify([
        firstPreview,
        replay,
        changed,
        recorded,
        await db.selectFrom('image_rebuild_previews').select('plan_json').execute(),
        await db
          .selectFrom('tasks')
          .select('payload_json')
          .where('task_type', '=', 'IMAGE_REBUILD')
          .execute(),
        await db.selectFrom('audit_logs').select('details_json').execute(),
      ]);
      for (const value of [initial, updated, secret]) assert.ok(!saved.includes(value));
      for (const id of [firstJob.taskId, queued.taskId, accepted.taskId]) {
        const logs = (await api.get('/api/v1/tasks/' + id + '/logs').expect(200)).body.data.content;
        assert.ok(logs.length > 0);
        for (const value of [initial, updated, secret]) assert.ok(!logs.includes(value));
      }
      assert.ok(!writes.some((path) => decodeURIComponent(path).includes(secret)));
      assert.equal((await db.selectFrom('deployment_records').select('id').execute()).length, 0);
    },
  );
}

test('SQLite project rebuild pins commits, checks inputs and records both generations without deploying', (t) =>
  checkRebuild(t));
test(
  'PostgreSQL project rebuild preserves pinned inputs and validates argument changes',
  { skip: !postgresTestUrl },
  async (t) => {
    const { withIsolatedPostgres } = await import('./helpers/isolated-postgres.js');
    await withIsolatedPostgres(postgresTestUrl!, (url) =>
      t.test('project, artifact, HTTP and worker lifecycle', (scoped) => checkRebuild(scoped, url)),
    );
  },
);

test(
  'live Engine uses Dockerfile defaults and supplied arguments while preserving the old tag and running container',
  { skip: !process.env.TEST_DOCKER_SOCKET || !process.env.TEST_DOCKER_IMAGE },
  async (t) => {
    const temp = await mkdtemp(join(tmpdir(), 'rebuild-live-'));
    t.after(() => rm(temp, { recursive: true, force: true }));
    const root = join(temp, 'src');
    await mkdir(root);
    const base = process.env.TEST_DOCKER_IMAGE!;
    await writeFile(
      join(root, 'Dockerfile'),
      [
        'FROM ' + base,
        'ARG CHANNEL=default',
        'LABEL org.veyops.test.channel="${CHANNEL}"',
        'COPY payload /payload',
      ].join('\n') + '\n',
    );
    await writeFile(join(root, 'payload'), randomUUID());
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
      const label = async (id: string) => {
        const image = await e.json<{ Config: { Labels: Record<string, string> } }>(
          '/images/' + encodeURIComponent(id) + '/json',
        );
        return image.Config.Labels['org.veyops.test.channel'];
      };
      let container: string | undefined;
      try {
        assert.equal(await label(old.Id), 'default');
        const { DockerResources } = await import('../infrastructure/docker/resources.js');
        const resources = new DockerResources(e);
        container = await resources.create(prefix, { Image: old.Id, Cmd: ['sleep', '120'] });
        await readBytes(await e.stream('/containers/' + container + '/start', 'POST'));
        const baseImage = await inspectImage(e, base);
        assert.ok(baseImage);
        await tagImage(e, baseImage.Id, oldRef);
        const rebuilt = await buildPreparedImage(e, recipe, {
          ...opts,
          reference: fresh,
          buildArgs: { CHANNEL: 'release-canary' },
        });
        assert.equal(await label(rebuilt.Id), 'release-canary');
        assert.notEqual(rebuilt.Id, old.Id);
        assert.equal(await label(old.Id), 'default');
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
        if (await inspectImage(e, old.Id)) await removeImage(e, old.Id);
      }
    });
  },
);

test(
  'live graph registers a service image and rebuilds it from authorized variables',
  { skip: !process.env.TEST_DOCKER_SOCKET || !process.env.TEST_DOCKER_IMAGE },
  async (t) => {
    await withLocalEngine(process.env.TEST_DOCKER_SOCKET!, AbortSignal.timeout(120000), (engine) =>
      checkRebuild(t, undefined, engine),
    );
  },
);
