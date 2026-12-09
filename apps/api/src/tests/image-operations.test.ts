import { Readable } from 'node:stream';
import { EngineError } from '../infrastructure/docker/engine';
import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID, randomBytes } from 'node:crypto';
import { mkdtemp, rm, writeFile, access, readFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { after, test } from 'node:test';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import type { SshOptions, SshTarget } from '../infrastructure/ssh/ssh.service';
import { imageTaskName, imageOperationSummary } from '../modules/images/image-operation.types';
import { dockerSaveFixture } from './helpers/docker-save-fixture';

test('image tasks show readable references while keeping the exact execution identity', () => {
  const run = '0fafdb42-3fc3-489b-901f-b7903b20a1b4';
  const imageId = 'sha256:' + 'a'.repeat(64);
  for (const [reference, title] of [
    ['branchpair/test:run-' + run, 'branchpair/test:run-0fafdb42'],
    ['veyops-build/' + run + ':' + run, '构建镜像 aaaaaaaaaaaa'],
    ['registry.example:5000/app:stable', 'registry.example:5000/app:stable'],
    ['example@' + imageId, 'example@sha256:aaaaaaaaaaaa…'],
    [imageId, 'aaaaaaaaaaaa'],
  ] as const) {
    const image = { operation: 'MIGRATE' as const, reference, imageId };
    assert.equal(imageTaskName(image), '迁移镜像 · ' + title);
    assert.equal(imageOperationSummary('task', image).reference, reference);
  }
});

const directoryPromise = mkdtemp(join(tmpdir(), 'veyops-images-'));
after(async () => rm(await directoryPromise, { recursive: true, force: true }));

async function imageOperations(url?: string) {
  const dir = await directoryPromise;
  const password = 'image-fixture-password';
  Object.assign(process.env, {
    DATA_DIR: dir,
    DATABASE_PATH: join(dir, 'fixture.db'),
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js');
  const { SystemSettingsService } = await import('../modules/system/system-settings.service.js');
  const { SshService } = await import('../infrastructure/ssh/ssh.service.js');
  const { ImageInventoryService } = await import('../modules/images/image-inventory.service.js');
  const { ArtifactPhysicalService } =
    await import('../modules/artifacts/artifact-physical.service.js');
  const { imageReference, validateExportDirectory } =
    await import('../modules/images/image-operation.dto.js');
  const { importPlatformIssue } = await import('../modules/images/image-operation-commands.js');
  const id = 'sha256:' + 'a'.repeat(64),
    protectedId = 'sha256:' + 'b'.repeat(64);
  let remoteDigest = id;
  const daemon = new Map<string, string>();
  let occupied = false;
  const servers = [randomUUID(), randomUUID(), randomUUID()];
  const armImage = {
    imageId: id,
    tags: [],
    os: 'linux',
    architecture: 'arm',
    variant: 'v7',
    platform: 'linux/arm/v7',
  };
  assert.match(importPlatformIssue(armImage, 'linux/arm')!, /无法核对架构变体/);
  assert.match(importPlatformIssue(armImage, 'linux/arm/v6')!, /linux\/arm\/v6/);
  assert.equal(importPlatformIssue(armImage, 'linux/arm/v7'), undefined);
  assert.equal(
    importPlatformIssue(
      { ...armImage, architecture: 'arm64', variant: 'v8', platform: 'linux/arm64/v8' },
      'linux/arm64',
    ),
    undefined,
  );
  const actions: { server: string; script: string }[] = [];
  const transfers: string[][] = [];
  const tagChecks: string[] = [];
  let waitingForCancellation = false;
  let failDownload = false;
  const imported: Buffer[] = [];
  const checkedImports: string[] = [];
  const available = new Map<string, string>();
  let importedId = '';
  let importConflicts: string[] = [];
  const ssh = {
    upload: async (_target: SshTarget, file: string) => {
      imported.push(await readFile(file));
    },
    withDocker: async (
      target: SshTarget,
      _options: unknown,
      run: (engine: unknown) => Promise<unknown>,
    ) =>
      run({
        json: async (path: string) => {
          if (path === '/info') return { ID: daemon.get(target.id) ?? target.id };
          if (path === '/images/json?all=1') {
            const entries = [...available].filter(([k]) => k.startsWith(target.id));
            return [...new Set(entries.map(([, v]) => v))].map((Id) => ({
              Id,
              Size: 1,
              Created: 1,
              RepoTags: entries
                .filter(([k, v]) => v === Id && !k.slice(target.id.length).startsWith('sha256:'))
                .map(([k]) => k.slice(target.id.length)),
            }));
          }
          if (path === '/containers/json?all=1')
            return occupied
              ? [{ Id: 'c', ImageID: id, State: 'exited', Names: ['/old-worker'], Mounts: [] }]
              : [];
          if (path === '/version')
            return {
              Os: 'linux',
              Arch: target.id === servers[2] && importedId ? 'arm64' : 'amd64',
            };
          if (path.startsWith('/containers/')) return [];
          const ref = decodeURIComponent(path.slice(8, -5));
          const found = available.get(target.id + ref);
          if (!found) throw new EngineError(404);
          return {
            Id: found,
            Os: 'linux',
            Architecture: 'amd64',
            RepoTags: [...available.entries()]
              .filter(
                ([k, v]) =>
                  k.startsWith(target.id) &&
                  v === found &&
                  !k.slice(target.id.length).startsWith('sha256:'),
              )
              .map(([k]) => k.slice(target.id.length)),
          };
        },
        stream: async (path: string, method: string) => {
          const url = new URL('http://fixture' + path);
          actions.push({ server: target.id, script: method + ' ' + path });
          if (url.pathname.startsWith('/distribution/'))
            return Readable.from([
              Buffer.from(JSON.stringify({ Descriptor: { digest: remoteDigest } })),
            ]);
          if (url.pathname.endsWith('/push'))
            return Readable.from([Buffer.from(JSON.stringify({ aux: { Digest: id } }))]);
          if (method === 'DELETE')
            available.delete(target.id + decodeURIComponent(url.pathname.slice('/images/'.length)));
          if (url.pathname === '/images/create') {
            if (target.id === servers[2]) throw new EngineError(503);
            available.set(target.id + url.searchParams.get('fromImage'), id);
          } else if (url.pathname.endsWith('/tag'))
            available.set(
              target.id + url.searchParams.get('repo') + ':' + url.searchParams.get('tag'),
              id,
            );
          return Readable.from([]);
        },
      }),
    execute: async (target: SshTarget, script: string, options: SshOptions) => {
      actions.push({ server: target.id, script });
      if (options.interactiveInput) {
        assert.equal(options.handshake?.line, 'VEYOPS_IMAGE_LOCKED');
        options.handshake.onReady();
        await options.interactiveInput(async () => {}, new AbortController().signal);
      }
      return { exitCode: 0 };
    },
  };
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue(ssh)
    .overrideProvider(ImageInventoryService)
    .useValue({
      refresh: async () => ({ stale: false }),
      artifactProtection: async () => new Map([[protectedId, ['Project A / released image']]]),
      assertTagWritable: async (_: string, ref: string) => tagChecks.push(ref),
      importTagConflicts: async () => importConflicts,
    })
    .overrideProvider(ArtifactPhysicalService)
    .useValue({
      registryAuth: async () => 'e30',
      loadVerifiedArchive: async (
        target: SshTarget,
        path: string,
        receipt: { checksum: string },
      ) => {
        const isImport = path.endsWith('import.tar');
        if (isImport) {
          checkedImports.push(receipt.checksum);
          available.set(target.id + 'example/app:v1', importedId);
        }
        available.set(target.id + (isImport ? importedId : id), isImport ? importedId : id);
        actions.push({ server: target.id, script: 'POST /images/load' });
      },
      withImageStage: async (
        _: SshTarget,
        _signal: AbortSignal,
        use: (dir: string) => Promise<unknown>,
      ) => use('/staging'),
      withDockerImageArchive: async (
        _: SshTarget,
        ref: string,
        imageId: string,
        signal: AbortSignal,
        use: (
          file: string,
          receipt: { checksum: string; sizeBytes: number },
          platform: string,
        ) => Promise<unknown>,
      ) => {
        assert.equal(imageId, id);
        if (ref === 'sample/blocked:v1') {
          waitingForCancellation = true;
          await delay(30000, undefined, { signal });
        }
        return use(
          '/source/image.tar.gz',
          { checksum: 'a'.repeat(64), sizeBytes: 4 },
          'linux/amd64',
        );
      },
      transferServerArchive: async (source: SshTarget, _file: string, target: SshTarget) => {
        transfers.push([source.id, target.id]);
        return { mode: 'DIRECT' };
      },
      downloadVerifiedArchive: async (_: SshTarget, _file: string, path: string) => {
        await writeFile(path, 'demo');
        if (failDownload) throw new Error('incomplete download');
      },
    })
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const api = request.agent(app.getHttpServer()),
      viewer = request.agent(app.getHttpServer()),
      other = request.agent(app.getHttpServer());
    const db = app.get(DatabaseService).db,
      worker = app.get(TaskWorkerService);
    const endpoint = '/api/v1/images/operations';
    await api.post(endpoint).send({}).expect(401);
    await api.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    const root = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const time = { created_at: Date.now(), updated_at: Date.now() };
    await db
      .insertInto('users')
      .values(
        (['VIEWER', 'OPERATOR'] as const).map((role) => ({
          id: randomUUID(),
          username: role.toLowerCase(),
          role,
          status: 'ACTIVE',
          password_hash: root.password_hash,
          ...time,
        })),
      )
      .execute();
    await viewer.post('/api/v1/auth/login').send({ username: 'viewer', password }).expect(201);
    await other.post('/api/v1/auth/login').send({ username: 'operator', password }).expect(201);
    await viewer.post(endpoint).send({ operation: 'DELETE' }).expect(403);
    const credential = (
      await api
        .post('/api/v1/credentials')
        .send({ name: 'Fixture SSH', type: 'SSH_PASSWORD', secret: { password: 'fixture' } })
        .expect(201)
    ).body.data;
    await db
      .insertInto('servers')
      .values(
        servers.map((server, i) => ({
          id: server,
          name: 'Fixture ' + i,
          host: '192.0.2.' + (i + 1),
          username: 'fixture',
          credential_id: credential.id,
          host_key_fingerprint: 'e'.repeat(64),
          ...time,
        })),
      )
      .execute();
    assert.equal(
      imageReference('registry.example:5000/team/name:Ver').canonical,
      'registry.example:5000/team/name:Ver',
    );
    assert.equal(imageReference('alpine').canonical, 'docker.io/library/alpine:latest');
    const selected = { serverId: servers[0], imageId: id, reference: 'sample/app:v1' };
    for (const dto of [
      { operation: 'PULL', references: ['ok:v1', 'bad;touch'], targetServerIds: [servers[0]] },
      { operation: 'PULL', references: ['ok:v1'], targetServerIds: [servers[0], randomUUID()] },
      {
        operation: 'PULL',
        references: ['busybox', 'docker.io/library/busybox:latest'],
        targetServerIds: [servers[0]],
      },
      { operation: 'MIGRATE', images: [selected], targetServerIds: [servers[0]] },
      {
        operation: 'EXPORT',
        images: [selected],
        destination: 'SERVER_DIRECTORY',
        directory: '/var/../etc',
      },
    ])
      await api.post(endpoint).send(dto).expect(400);
    assert.throws(() => validateExportDirectory('/tmp/test\npath'));
    assert.equal(
      (
        await db
          .selectFrom('tasks')
          .select('id')
          .where('task_type', '=', 'IMAGE_OPERATION')
          .execute()
      ).length,
      0,
    );
    const start = async (body: object) =>
      (await api.post(endpoint).send(body).expect(201)).body.data.tasks as {
        id: string;
        downloadUrl?: string;
      }[];
    const finish = async (taskId: string, status: string) => {
      for (let i = 0; i < 400; i++) {
        await worker.tick();
        const task = (await api.get('/api/v1/tasks/' + taskId).expect(200)).body.data;
        if (!['PENDING', 'RUNNING', 'CANCEL_REQUESTED'].includes(task.status)) {
          assert.equal(task.status, status, task.errorSummary);
          return task;
        }
        await delay(30);
      }
      assert.fail('image worker did not finish');
    };
    const pulls = await start({
      operation: 'PULL',
      references: ['sample/app:v2', 'sample/api@' + id],
      targetServerIds: [servers[1], servers[2]],
    });
    assert.equal(pulls.length, 2);
    for (const task of pulls) await finish(task.id, 'PARTIAL_FAILED');
    assert.equal(tagChecks.filter((ref) => ref === 'sample/app:v2').length, 2);
    const deletion = { operation: 'DELETE', images: [selected] };
    const previewDelete = () =>
      api
        .post(endpoint + '/delete-preview')
        .send(deletion)
        .expect(201);
    available.set(servers[0] + protectedId, protectedId);
    const registered = {
      operation: 'DELETE',
      images: [{ serverId: servers[0], imageId: protectedId }],
    };
    await api.post(endpoint).send(registered).expect(409);
    const blocked = (
      await api
        .post(endpoint + '/delete-preview')
        .send(registered)
        .expect(201)
    ).body.data;
    assert.deepEqual(blocked.items[0].reasons, ['Project A / released image']);
    await viewer
      .post(endpoint + '/delete-preview')
      .send(deletion)
      .expect(403);
    available.set(servers[0] + selected.reference, id);
    available.set(servers[0] + id, id);
    occupied = true;
    const used = (await previewDelete()).body.data;
    assert.equal(used.canDelete, false);
    assert.match(used.items[0].reasons.join(), /old-worker.*exited/);
    occupied = false;
    const reviewed = (await previewDelete()).body.data;
    assert.equal(reviewed.canDelete, true);
    const approved = { ...deletion, deleteReview: reviewed.review };
    available.set(servers[0] + 'other:v1', id);
    await api.post(endpoint).send(approved).expect(409);
    available.delete(servers[0] + 'other:v1');
    daemon.set(servers[0]!, 'replacement');
    await api.post(endpoint).send(approved).expect(409);
    daemon.delete(servers[0]!);
    const [switched] = await start(approved);
    daemon.set(servers[0]!, 'replacement');
    await finish(switched!.id, 'FAILED');
    daemon.delete(servers[0]!);
    const [repinned] = await start(approved);
    await db
      .insertInto('docker_fleet_pins')
      .values({
        engine_id: servers[0]!,
        kind: 'image',
        name: id,
        actor: root.id,
        created_at: Date.now(),
      })
      .execute();
    await finish(repinned!.id, 'FAILED');
    assert.match((await previewDelete()).body.data.items[0].reasons.join(), /人工保护/);
    await db.deleteFrom('docker_fleet_pins').where('engine_id', '=', servers[0]!).execute();
    const [inUse] = await start(approved);
    occupied = true;
    await finish(inUse!.id, 'FAILED');
    occupied = false;
    const [socketChanged] = await start({
      operation: 'TAG',
      images: [selected],
      newReference: 'never:write',
    });
    await db
      .updateTable('servers')
      .set({ docker_socket_path: '/run/user/1000/docker.sock' })
      .where('id', '=', servers[0]!)
      .execute();
    await finish(socketChanged!.id, 'FAILED');
    await db
      .updateTable('servers')
      .set({ docker_socket_path: '/var/run/docker.sock' })
      .where('id', '=', servers[0]!)
      .execute();
    assert.equal(
      actions.some((a) => a.script.startsWith('DELETE /images/') || a.script.includes('never')),
      false,
    );
    const [removed] = await start(approved);
    await finish(removed!.id, 'SUCCESS');
    assert.ok(
      actions.some(
        (a) => a.script === 'DELETE /images/' + encodeURIComponent(id) + '?force=0&noprune=1',
      ),
    );
    available.set(servers[0] + id, id);
    const label = 'registry.test/team/api:tested';
    const [tag] = await start({ operation: 'TAG', images: [selected], newReference: label });
    await finish(tag!.id, 'SUCCESS');
    assert.equal(available.get(servers[0] + label), id);
    const registry = (
      await api
        .post('/api/v1/registries')
        .send({ name: 'Phase 2', registryUrl: 'registry.test' })
        .expect(201)
    ).body.data;
    const tagged = { ...selected, reference: label };
    const [push] = await start({ operation: 'PUSH', images: [tagged], registryId: registry.id });
    await finish(push!.id, 'SUCCESS');
    assert.ok(actions.some((a) => a.script.includes('/push?tag=tested')));
    remoteDigest = protectedId;
    const [changedRemote] = await start({
      operation: 'PUSH',
      images: [tagged],
      registryId: registry.id,
    });
    await finish(changedRemote!.id, 'FAILED');
    available.set(servers[0] + label, protectedId);
    const [stale] = await start({ operation: 'TAG', images: [selected], newReference: label });
    await finish(stale!.id, 'FAILED');
    assert.equal(available.get(servers[0] + label), protectedId);
    available.set(servers[0] + label, id);
    const [untag] = await start({ operation: 'UNTAG', images: [tagged] });
    await finish(untag!.id, 'SUCCESS');
    assert.equal(available.get(servers[0] + label), undefined);
    assert.equal(available.get(servers[0] + id), id);
    const [last] = await start({ operation: 'UNTAG', images: [selected] });
    await finish(last!.id, 'FAILED');
    await viewer
      .post(endpoint)
      .send({ operation: 'CREATE_CONTAINER', images: [selected] })
      .expect(403);
    const migrated = await start({
      operation: 'MIGRATE',
      images: [selected],
      targetServerIds: servers.slice(1),
    });
    await finish(migrated[0]!.id, 'SUCCESS');
    assert.equal(actions.filter((a) => a.script.includes('POST /images/load')).length, 2);
    assert.deepEqual(transfers.map((t) => t[1]).sort(), servers.slice(1).sort());
    await app.get(SystemSettingsService).update({ maxConcurrentFlowsPerServer: 1 }, root.id);
    const [holding] = await start({
      operation: 'MIGRATE',
      images: [{ ...selected, reference: 'sample/blocked:v1' }],
      targetServerIds: [servers[1]],
    });
    for (let i = 0; i < 100 && !waitingForCancellation; i++) {
      await worker.tick();
      await delay(20);
    }
    assert.ok(waitingForCancellation, 'first transfer acquired its source and destination');
    const [queued] = await start({
      operation: 'MIGRATE',
      images: [selected],
      targetServerIds: [servers[2]],
    });
    await worker.tick();
    await delay(150);
    const participants = await db
      .selectFrom('task_targets')
      .select(['server_id', 'status'])
      .where('task_id', '=', queued!.id)
      .execute();
    assert.equal(participants.length, 2);
    assert.ok(
      participants.every((target) => target.status === 'PENDING'),
      'busy source keeps both slots queued',
    );
    await api.post('/api/v1/tasks/' + holding!.id + '/cancel').expect(201);
    await finish(holding!.id, 'CANCELLED');
    await finish(queued!.id, 'SUCCESS');
    assert.deepEqual(
      (
        await db
          .selectFrom('task_targets')
          .select('status')
          .where('task_id', '=', holding!.id)
          .execute()
      ).map((row) => row.status),
      ['CANCELLED', 'CANCELLED'],
    );
    const directories = await start({
      operation: 'EXPORT',
      images: [selected],
      destination: 'SERVER_DIRECTORY',
      directory: '~/demo exports',
      targetServerIds: [servers[0], servers[2]],
    });
    await finish(directories[0]!.id, 'SUCCESS');
    assert.equal(actions.filter((a) => a.script.includes('ln -T --')).length, 2);
    assert.equal(actions.filter((a) => a.script.includes('POST /images/load')).length, 2);
    const [download] = await start({
      operation: 'EXPORT',
      images: [selected],
      destination: 'DOWNLOAD',
    });
    const task = await finish(download!.id, 'SUCCESS');
    assert.equal(task.imageOperation.downloadUrl, download!.downloadUrl);
    await viewer.get(download!.downloadUrl!).expect(403);
    await other.get(download!.downloadUrl!).expect(403);
    await api.get(download!.downloadUrl!.replace(servers[0]!, servers[1]!)).expect(404);
    await api
      .get(download!.downloadUrl!)
      .expect(200)
      .expect('content-type', 'application/gzip')
      .expect('content-length', '4');
    const row = await db
      .selectFrom('tasks')
      .select('log_file_key')
      .where('id', '=', download!.id)
      .executeTakeFirstOrThrow();
    const file = join(dir, row.log_file_key! + '.image.tar.gz');
    await access(file);
    await api.delete('/api/v1/tasks/' + download!.id).expect(200);
    await assert.rejects(access(file));
    await api.get(download!.downloadUrl!).expect(404);
    failDownload = true;
    const [broken] = await start({
      operation: 'EXPORT',
      images: [selected],
      destination: 'DOWNLOAD',
    });
    await finish(broken!.id, 'FAILED');
    const failedRow = await db
      .selectFrom('tasks')
      .select('log_file_key')
      .where('id', '=', broken!.id)
      .executeTakeFirstOrThrow();
    const failedPath = join(dir, failedRow.log_file_key! + '.image.tar.gz');
    await assert.rejects(access(failedPath));
    await assert.rejects(access(failedPath + '.part'));
    await api.get(broken!.downloadUrl!).expect(404);

    const imports = (serverId: string) => '/api/v1/images/servers/' + serverId + '/imports';
    const endpointA = imports(servers[0]!);
    const { archive, imageId } = dockerSaveFixture();
    const preview = (serverId: string) =>
      api
        .post(imports(serverId) + '/preview')
        .type('application/octet-stream')
        .send(archive)
        .expect(201);
    await viewer
      .post(endpointA + '/preview')
      .type('application/octet-stream')
      .send(archive)
      .expect(403);
    await api
      .post(endpointA + '/preview')
      .send({ archive: 'base64' })
      .expect(415);
    await api
      .post(endpoint)
      .send({ operation: 'IMPORT', targetServerIds: [servers[0]] })
      .expect(400);
    importedId = imageId;
    const wrongArch = (await preview(servers[2]!)).body.data;
    assert.equal(wrongArch.targetPlatform, 'linux/arm64');
    assert.equal(wrongArch.canImport, false);
    await api.post(imports(servers[2]!) + '/' + wrongArch.uploadId + '/confirm').expect(409);
    assert.equal(imported.length, 0);

    const ready = (await preview(servers[0]!)).body.data;
    assert.equal(ready.canImport, true);
    assert.equal(ready.images[0].imageId, imageId);
    assert.deepEqual(ready.images[0].tags, ['example/app:v1']);
    assert.equal(ready.sizeBytes, archive.length);
    const confirmation = endpointA + '/' + ready.uploadId + '/confirm';
    daemon.set(servers[0]!, 'replacement');
    await api.post(confirmation).expect(409);
    daemon.delete(servers[0]!);
    await other.post(confirmation).expect(404);
    await api.post(imports(servers[1]!) + '/' + ready.uploadId + '/confirm').expect(404);
    await db
      .updateTable('servers')
      .set({ host: '192.0.2.99' })
      .where('id', '=', servers[0]!)
      .execute();
    await api.post(confirmation).expect(409);
    await db
      .updateTable('servers')
      .set({ host: '192.0.2.1' })
      .where('id', '=', servers[0]!)
      .execute();
    importConflicts = ['目标标签关联已登记产物，请从产物详情管理'];
    await api.post(confirmation).expect(409);
    importConflicts = [];
    const [first, second] = await Promise.all([
      api.post(confirmation).expect(201),
      api.post(confirmation).expect(201),
    ]);
    const taskId = first.body.data.tasks[0].id;
    assert.equal(second.body.data.tasks[0].id, taskId);
    const completed = await finish(taskId, 'SUCCESS');
    assert.equal(completed.type, 'IMAGE_OPERATION');
    assert.equal(completed.imageOperation.operation, 'IMPORT');
    assert.equal(completed.imageOperation.archive.checksum, ready.checksum);
    assert.deepEqual(imported, [archive]);
    assert.deepEqual(checkedImports, [ready.checksum]);
    const changed = (await preview(servers[0]!)).body.data;
    const changedId = (await api.post(endpointA + '/' + changed.uploadId + '/confirm').expect(201))
      .body.data.tasks[0].id;
    importConflicts = ['目标标签已用于其他镜像'];
    await finish(changedId, 'FAILED');
    assert.equal(checkedImports.length, 1, 'worker must recheck live tags before calling Docker');
    const importTask = await db
      .selectFrom('tasks')
      .select('log_file_key')
      .where('id', '=', taskId)
      .executeTakeFirstOrThrow();
    const importFile = join(dir, importTask.log_file_key! + '.image-import.tar');
    await access(importFile);
    await api.delete('/api/v1/tasks/' + taskId).expect(200);
    await assert.rejects(access(importFile));
    await api.post(confirmation).expect(410);
  } finally {
    await app.close();
  }
}
test('SQLite image operations enforce identity, queue batches and retain imported and exported archives with their task', () =>
  imageOperations());
test(
  'PostgreSQL image operations enforce identity, queue batches and retain imported and exported archives with their task',
  { skip: !process.env.VEYOPS_TEST_POSTGRES_URL },
  async () => {
    process.env.DATA_DIR = await directoryPromise;
    const { withIsolatedPostgres, postgresTestUrl } =
      await import('./helpers/isolated-postgres.js');
    await withIsolatedPostgres(postgresTestUrl!, imageOperations);
  },
);
