import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { setTimeout as delay } from 'node:timers/promises';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import {
  ConfigFileTransport,
  type FileReading,
  type FileWriteResult,
} from '../modules/servers/config-file-transport';
import type { SshTarget } from '../infrastructure/ssh/ssh.service';
import { sourceDigest } from '../modules/config-files/config-file-source';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

async function verify(url?: string) {
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const entries = new Map<string, string>(),
    backups = new Map<string, string | undefined>();
  const hits: string[] = [];
  let loseApplyReply = false;
  const reading = (target: SshTarget, includeContent: boolean): FileReading => {
    const content = entries.get(target.id);
    return content === undefined
      ? { state: 'MISSING', token: 'vacant-' + target.id, digest: null }
      : {
          state: 'PRESENT',
          digest: sourceDigest(content),
          token: 'version-' + sourceDigest(content),
          ...(includeContent && { content }),
        };
  };
  const transport = {
    read: async (t: SshTarget, _path: string, withText: boolean) => reading(t, withText),
    async apply(
      t: SshTarget,
      input: Parameters<ConfigFileTransport['apply']>[1],
    ): Promise<FileWriteResult> {
      hits.push(t.id);
      if (reading(t, false).token !== input.expected.token)
        return { status: 'CONFLICT', digest: null };
      if (input.validation === 'JSON')
        try {
          JSON.parse(input.content);
        } catch {
          return { status: 'VALIDATION_FAILED', digest: null };
        }
      backups.set(input.operationId, entries.get(t.id));
      entries.set(t.id, input.content);
      if (loseApplyReply) return { status: 'UNKNOWN', digest: null };
      return { status: 'APPLIED', digest: sourceDigest(input.content) };
    },
    async restore(
      t: SshTarget,
      input: Parameters<ConfigFileTransport['restore']>[1],
    ): Promise<FileWriteResult> {
      assert.ok(backups.has(input.operationId));
      const previous = backups.get(input.operationId);
      if (previous === undefined) entries.delete(t.id);
      else entries.set(t.id, previous);
      return { status: 'RESTORED', digest: previous === undefined ? null : sourceDigest(previous) };
    },
  };
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(ConfigFileTransport)
    .useValue(transport)
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db,
      worker = app.get(TaskWorkerService);
    const api = '/api/v1',
      base = api + '/config-files',
      server = app.getHttpServer(),
      admin = request.agent(server),
      viewer = request.agent(server),
      operator = request.agent(server),
      other = request.agent(server);
    await admin
      .post(api + '/auth/login')
      .send({ username: 'root', password })
      .expect(201);
    const root = await db
      .selectFrom('users')
      .select('password_hash')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const times = { created_at: Date.now(), updated_at: Date.now() };
    for (const [username, role, client] of [
      ['viewer', 'VIEWER', viewer],
      ['operator', 'OPERATOR', operator],
      ['other', 'OPERATOR', other],
    ] as const) {
      await db
        .insertInto('users')
        .values({ id: randomUUID(), username, role, ...root, ...times })
        .execute();
      await client
        .post(api + '/auth/login')
        .send({ username, password })
        .expect(201);
    }
    const credential = (
      await admin
        .post(api + '/credentials')
        .send({ name: 'config', type: 'SSH_PASSWORD', secret: { password: 'fixture' } })
        .expect(201)
    ).body.data;
    const ids = [randomUUID(), randomUUID(), randomUUID()];
    const [a, b, c] = ids;
    await db
      .insertInto('servers')
      .values(
        ids.map((id, i) => ({
          id,
          name: 'host' + i,
          host: 'host' + i + '.test',
          username: 'ops',
          credential_id: credential.id,
          host_key_fingerprint: 'a'.repeat(64),
          ...times,
        })),
      )
      .execute();
    const groupId = (
      await admin
        .post(api + '/server-groups')
        .send({ name: 'web', serverIds: ids })
        .expect(201)
    ).body.data.id;
    const source = '{"token":"' + randomBytes(18).toString('hex') + '"}',
      prior = '{"changed":false}';
    const input = {
      groupId,
      path: '/etc/example/app.json',
      referenceServerId: a,
      sensitive: true,
      validation: 'JSON',
    };
    entries.set(a, source);
    entries.set(b, prior);
    await viewer
      .post(base + '/previews')
      .send(input)
      .expect(403);
    const preview = (
      await operator
        .post(base + '/previews')
        .send(input)
        .expect(201)
    ).body.data;
    assert.deepEqual(
      preview.targets.map((t: { state: string }) => t.state),
      ['SAME', 'DIFFERENT', 'MISSING'],
    );
    assert.ok(!JSON.stringify(preview).includes(source.slice(10, 25)));
    assert.ok(preview.targets.every((t: object) => !('diff' in t)));
    const submit = base + '/previews/' + preview.id + '/confirm';
    await other
      .post(submit)
      .send({ serverIds: [b, c], createServerIds: [c] })
      .expect(403);
    await operator
      .post(submit)
      .send({ serverIds: [b, c], createServerIds: [] })
      .expect(400);
    entries.set(b, 'administrator changed this file');
    const confirmBody = { serverIds: [b, c], createServerIds: [c] };
    const [one, two] = await Promise.all([
      operator.post(submit).send(confirmBody).expect(201),
      operator.post(submit).send(confirmBody).expect(201),
    ]);
    const taskId = one.body.data.taskId;
    assert.equal(two.body.data.taskId, taskId);
    await operator
      .post(submit)
      .send({ serverIds: [b], createServerIds: [] })
      .expect(409);
    async function finish(id: string) {
      for (let i = 0; i < 300; i++) {
        await worker.tick();
        const row = await db
          .selectFrom('tasks')
          .select('status')
          .where('id', '=', id)
          .executeTakeFirstOrThrow();
        if (!['PENDING', 'RUNNING', 'CANCEL_REQUESTED'].includes(row.status)) return row.status;
        await delay(20);
      }
      assert.fail('配置任务未完成');
    }
    assert.equal(await finish(taskId), 'PARTIAL_FAILED');
    const taskPath = base + '/tasks/' + taskId;
    const detail = (await operator.get(taskPath).expect(200)).body.data;
    assert.deepEqual(
      detail.targets.map((t: { status: string }) => t.status),
      ['CONFLICT', 'APPLIED'],
    );
    assert.deepEqual(hits.sort(), [b, c].sort());
    assert.equal(entries.get(b), 'administrator changed this file');
    assert.equal(entries.get(c), source);
    const readonly = (await viewer.get(taskPath).expect(200)).body.data;
    assert.ok(
      readonly.targets.every(
        (t: { canRestore: boolean; canRetry: boolean }) => !t.canRestore && !t.canRetry,
      ),
    );
    await other
      .post(taskPath + '/retry-preview')
      .send({ serverIds: [b] })
      .expect(403);
    await operator
      .post(taskPath + '/retry-preview')
      .send({ serverIds: [c] })
      .expect(409);
    const retry = (
      await operator
        .post(taskPath + '/retry-preview')
        .send({ serverIds: [b] })
        .expect(201)
    ).body.data;
    assert.notEqual(retry.id, preview.id);
    assert.deepEqual(
      retry.targets.map((t: { serverId: string }) => t.serverId),
      [b],
    );
    const generic = await db
      .selectFrom('task_targets')
      .select('id')
      .where('task_id', '=', taskId)
      .where('server_id', '=', b)
      .executeTakeFirstOrThrow();
    await operator
      .post(api + '/tasks/' + taskId + '/targets/' + generic.id + '/retry')
      .send({ confirmed: true })
      .expect(409);
    const restored = (
      await operator
        .post(taskPath + '/restore')
        .send({ serverId: c })
        .expect(201)
    ).body.data.taskId;
    assert.equal(
      (
        await operator
          .post(taskPath + '/restore')
          .send({ serverId: c })
          .expect(201)
      ).body.data.taskId,
      restored,
    );
    await db
      .updateTable('tasks')
      .set({ finished_at: Date.now() - 8 * 86400_000 })
      .where('id', '=', taskId)
      .execute();
    await operator.post(base + '/previews').send(input).expect(201);
    const retained = await db
      .selectFrom('config_file_previews')
      .select('encrypted_source')
      .where('id', '=', preview.id)
      .executeTakeFirstOrThrow();
    assert.ok(retained.encrypted_source, '待执行的恢复任务仍引用这个预览');
    assert.equal(await finish(restored), 'SUCCESS');
    assert.equal(entries.has(c), false);
    assert.equal((await operator.get(taskPath).expect(200)).body.data.targets[1].restored, true);
    // The write and backup exist even if the SSH reply is lost. Recovery must
    // address the original operation, including after the reference text expires.
    const lostPreview = (
      await operator
        .post(base + '/previews')
        .send({ ...input, serverIds: [a, b], groupId: undefined })
        .expect(201)
    ).body.data;
    const lostId = (
      await operator
        .post(base + '/previews/' + lostPreview.id + '/confirm')
        .send({ serverIds: [b], createServerIds: [] })
        .expect(201)
    ).body.data.taskId;
    loseApplyReply = true;
    assert.equal(await finish(lostId), 'NEEDS_ATTENTION');
    loseApplyReply = false;
    assert.equal(entries.get(b), source);
    const lostPath = base + '/tasks/' + lostId;
    await db
      .updateTable('config_file_previews')
      .set({ encrypted_source: null })
      .where('id', '=', lostPreview.id)
      .execute();
    const lostTarget = (await operator.get(lostPath).expect(200)).body.data.targets[0];
    assert.equal(lostTarget.status, 'UNKNOWN');
    assert.equal(lostTarget.canRestore, true);
    assert.equal(lostTarget.canRetry, false);
    // A worker can also lose its lease before persisting the transport outcome.
    await db
      .updateTable('config_file_changes')
      .set({ result: null })
      .where('task_id', '=', lostId)
      .execute();
    const interrupted = (await operator.get(lostPath).expect(200)).body.data.targets[0];
    assert.equal(interrupted.status, 'NEEDS_ATTENTION');
    assert.equal(interrupted.canRestore, true);
    const recovery = (
      await operator
        .post(lostPath + '/restore')
        .send({ serverId: b })
        .expect(201)
    ).body.data;
    assert.equal(await finish(recovery.taskId), 'SUCCESS');
    assert.equal(entries.get(b), 'administrator changed this file');
    const wrong = await operator
      .post(base + '/previews')
      .send({
        serverIds: [b],
        path: input.path,
        content: 'invalid JSON',
        sensitive: false,
        validation: 'JSON',
      })
      .expect(201);
    assert.ok(wrong.body.data.targets[0].diff.lines.length > 0);
    const invalid = (
      await operator
        .post(base + '/previews/' + wrong.body.data.id + '/confirm')
        .send({ serverIds: [b], createServerIds: [] })
        .expect(201)
    ).body.data.taskId;
    assert.equal(await finish(invalid), 'FAILED');
    assert.equal(
      (await operator.get(base + '/tasks/' + invalid)).body.data.targets[0].status,
      'VALIDATION_FAILED',
    );
    const revoked = (
      await operator
        .post(base + '/previews/' + retry.id + '/confirm')
        .send({ serverIds: [b], createServerIds: [] })
        .expect(201)
    ).body.data.taskId;
    await db.updateTable('servers').set({ host: 'rebound.test' }).where('id', '=', b).execute();
    const attempts = hits.length;
    assert.equal(await finish(revoked), 'FAILED');
    assert.equal(hits.length, attempts);
    const persisted = JSON.stringify(
      await db.selectFrom('config_file_previews').selectAll().execute(),
    );
    const audit = JSON.stringify(await db.selectFrom('audit_logs').selectAll().execute());
    const payload = JSON.stringify(await db.selectFrom('tasks').selectAll().execute());
    const logs = (await operator.get(api + '/tasks/' + taskId + '/logs').expect(200)).body;
    for (const data of [persisted, audit, payload, JSON.stringify(logs)])
      assert.ok(!data.includes(source.slice(10, 25)), 'unexpected secret in history');
    await operator
      .post(taskPath + '/retry-preview')
      .send({ serverIds: [b] })
      .expect(409);
    // Large uploaded text must reach the explicit route while normal login remains on Nest's parser.
    const large = await operator
      .post(base + '/previews')
      .send({
        serverIds: [c],
        path: input.path,
        content: 'x'.repeat(220_000),
        sensitive: true,
        validation: 'NONE',
      })
      .expect(201);
    const wiped = await db
      .selectFrom('config_file_previews')
      .select('encrypted_source')
      .where('id', '=', preview.id)
      .executeTakeFirstOrThrow();
    assert.equal(wiped.encrypted_source, null);
    await db
      .updateTable('config_file_previews')
      .set({ expires_at: Date.now() - 1 })
      .where('id', '=', large.body.data.id)
      .execute();
    await operator
      .post(base + '/previews/' + large.body.data.id + '/confirm')
      .send({ serverIds: [c], createServerIds: [c] })
      .expect(409);
  } finally {
    await app.close();
  }
}
test('SQLite config file distribution freezes hosts, preserves private content and rechecks on retry/restore', () =>
  verify());
test(
  'PostgreSQL config file distribution freezes hosts, preserves private content and rechecks on retry/restore',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, (url) => verify(url)),
);
