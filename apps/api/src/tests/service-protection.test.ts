import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test, type TestContext } from 'node:test';
import { testGateway } from './helpers/graph-gateway';
import { setTimeout as delay } from 'node:timers/promises';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';
import type {
  BackupVault,
  PhysicalCopy,
} from '../modules/service-protection/postgres-protection-engine';

async function exercise(t: TestContext, databaseUrl?: string) {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-service-protection-'));
  const password = randomBytes(24).toString('hex');
  const environment = {
    DATA_DIR: dir,
    DATABASE_PATH: join(dir, 'state.sqlite'),
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    DATABASE_URL: databaseUrl ?? '',
    WORKER_ENABLED: 'false',
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  };
  const previous = Object.fromEntries(Object.keys(environment).map((k) => [k, process.env[k]]));
  Object.assign(process.env, environment);
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const { TaskWorkerService } = await import('../modules/tasks/task-worker.service.js');
  const { PostgresProtectionEngine, ProtectionEngineError } =
    await import('../modules/service-protection/postgres-protection-engine.js');
  const { ServiceProtectionService } =
    await import('../modules/service-protection/service-protection.service.js');
  const removable: string[] = [];
  let failRemove = false;
  let failBackup = false;
  let verifyFailure = false;
  let backupCalls = 0;
  const io = {
    async backup(id: string): Promise<PhysicalCopy> {
      backupCalls++;
      if (failBackup) throw new ProtectionEngineError('STORAGE_FAILED');
      return {
        id,
        path: '/vault/.veyops-postgres/' + id + '.dump',
        size: 100,
        sha256: 'a'.repeat(64),
        sourceHostId: 'b'.repeat(64),
        storageHostId: 'c'.repeat(64),
        sourceSystemId: '981234',
      };
    },
    async verify(copy: PhysicalCopy, vault: BackupVault) {
      assert.equal(copy.path, vault.directory + '/.veyops-postgres/' + copy.id + '.dump');
      if (verifyFailure) throw new ProtectionEngineError('INTEGRITY_FAILED');
      return { database: 'veyops_verify_' + 'a'.repeat(32) };
    },
    async remove(copy: PhysicalCopy) {
      if (failRemove) throw new ProtectionEngineError('STORAGE_FAILED');
      removable.push(copy.id);
    },
  };
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(PostgresProtectionEngine)
    .useValue(io)
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  try {
    configureApp(app);
    await app.init();
    const db = app.get(DatabaseService).db;
    const server = await testGateway(
      t,
      app,
      'service-protection,service-protection-jobs,servers,credentials',
      process.env.VEYOPS_TEST_PROTECTION_GATEWAY,
    );
    const api = request.agent(server);
    const viewer = request.agent(server);
    const operator = request.agent(server);
    const base = '/api/v1';
    const p = randomUUID(),
      svc = randomUUID();
    const path = base + '/projects/' + p + '/services/' + svc + '/data-protection';
    await api.get(path).expect(401);
    await api
      .post(base + '/auth/login')
      .send({ username: 'root', password })
      .expect(201);
    const root = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const time = { created_at: Date.now(), updated_at: Date.now() };
    for (const role of ['VIEWER', 'OPERATOR'] as const) {
      await db
        .insertInto('users')
        .values({
          id: randomUUID(),
          username: role.toLowerCase(),
          role,
          status: 'ACTIVE',
          password_hash: root.password_hash,
          ...time,
        })
        .execute();
      await (role === 'VIEWER' ? viewer : operator)
        .post(base + '/auth/login')
        .send({ username: role.toLowerCase(), password })
        .expect(201);
    }
    const ssh = (
      await api
        .post(base + '/credentials')
        .send({ name: 'fixture ssh', type: 'SSH_PASSWORD', secret: { password } })
        .expect(201)
    ).body.data.id;
    const cred = (
      await api
        .post(base + '/credentials')
        .send({
          name: 'fixture postgres',
          type: 'USERNAME_PASSWORD',
          secret: { username: 'protect', password },
        })
        .expect(201)
    ).body.data.id;
    const servers = [randomUUID(), randomUUID(), randomUUID()];
    await db
      .insertInto('servers')
      .values(
        servers.map((id, i) => ({
          id,
          name: 'fixture ' + i,
          host: '192.0.2.' + (i + 1),
          host_key_fingerprint: String(i + 1).repeat(64),
          username: 'ops',
          credential_id: ssh,
          ...time,
        })),
      )
      .execute();
    await db
      .insertInto('projects')
      .values({ id: p, slug: 'pg-tests', name: 'pg tests', created_by: root.id, ...time })
      .execute();
    await db
      .insertInto('services')
      .values({ id: svc, project_id: p, slug: 'pg', name: 'PG', ...time })
      .execute();
    const marker = randomUUID();
    const config = {
      source: { serverId: servers[0], database: 'app', port: 5432, credentialId: cred },
      storage: { serverId: servers[1], directory: '/vault' },
      validation: { serverId: servers[2], database: 'postgres', port: 5432, credentialId: cred },
      check: { schema: 'public', table: 'records', column: 'marker', value: marker },
      timeZone: 'Asia/Shanghai',
      retentionDays: 1,
      cron: '* * * * *',
      expectedRevision: 0,
    };
    await viewer.post(path + '/backups').expect(403);
    await operator.put(path).send(config).expect(403);
    await api
      .put(path)
      .send({ ...config, storage: { ...config.storage, serverId: servers[0] } })
      .expect(400);
    await api
      .put(path)
      .send({ ...config, validation: config.source })
      .expect(400);
    await api
      .put(path)
      .send({ ...config, storage: { ...config.storage, directory: '/vault/../etc' } })
      .expect(400);
    await api.put(path).send(config).expect(409);
    const { nonce } = await db
      .selectFrom('credentials')
      .select('nonce')
      .where('id', '=', ssh)
      .executeTakeFirstOrThrow();
    await db
      .updateTable('servers')
      .set({ automatic_execution_credential_nonce: nonce })
      .where('id', 'in', servers)
      .execute();
    await api
      .put(path)
      .send({ ...config, cron: '* * * * * *' })
      .expect(400);
    const { nextAt } = (await api.put(path).send(config).expect(200)).body.data;
    const vaultRefs = (
      await api.get(base + '/servers/' + servers[1] + '/project-references').expect(200)
    ).body.data;
    assert.ok(
      vaultRefs.some((project: { references: { sourceKind: string; serviceId: string }[] }) =>
        project.references.some(
          (ref) => ref.sourceKind === 'SERVICE_PROTECTION' && ref.serviceId === svc,
        ),
      ),
    );
    await api.delete(base + '/servers/' + servers[1]).expect(409);
    await api.delete(base + '/credentials/' + cred).expect(409);
    await api.put(path).send(config).expect(409);
    const detail = async () => (await operator.get(path).expect(200)).body.data;
    const readonly = (await viewer.get(path).expect(200)).body.data;
    assert.equal(readonly.config.check, null);
    assert.ok(!JSON.stringify(readonly).includes(cred));
    assert.ok(!JSON.stringify(readonly).includes(marker));
    assert.equal(readonly.latestBackup, null);
    assert.equal(readonly.latestVerification, null);
    const scheduler = app.get(ServiceProtectionService);
    const broken = randomUUID();
    await db
      .insertInto('services')
      .values({ id: broken, project_id: p, slug: 'broken-plan', name: 'Broken fixture', ...time })
      .execute();
    const plan = await db
      .selectFrom('service_protection_configs')
      .selectAll()
      .where('service_id', '=', svc)
      .executeTakeFirstOrThrow();
    await db
      .insertInto('service_protection_configs')
      .values({
        ...plan,
        service_id: broken,
        config_json: '{}',
        next_at: nextAt - 1,
        cleanup_at: nextAt + 86_400_000,
      })
      .execute();

    await Promise.all([scheduler.scheduleDue(nextAt), scheduler.scheduleDue(nextAt)]);
    const scheduled = (await detail()).jobs;
    assert.equal(scheduled.length, 1);
    const worker = app.get(TaskWorkerService);
    const submit = async (action: string) =>
      (await operator.post(path + action).expect(201)).body.data.taskId as string;
    const settle = async (id: string) => {
      await worker.tick();
      const deadline = Date.now() + 10_000;
      while (Date.now() < deadline) {
        const state = await db
          .selectFrom('tasks')
          .select('status')
          .where('id', '=', id)
          .executeTakeFirstOrThrow();
        if (!['RUNNING', 'PENDING', 'CANCEL_REQUESTED'].includes(state.status)) return state.status;
        await delay(20);
      }
      throw Error('Service protection task timed out');
    };
    const backup = async () => {
      assert.equal(await settle(await submit('/backups')), 'SUCCESS');
      return (await detail()).latestBackup.id as string;
    };
    assert.deepEqual(await Promise.all([submit('/backups'), submit('/backups')]), [
      scheduled[0].taskId,
      scheduled[0].taskId,
    ]);
    await api
      .put(path)
      .send({ ...config, expectedRevision: 1 })
      .expect(409);
    assert.equal(await settle(scheduled[0].taskId), 'SUCCESS');
    assert.equal(backupCalls, 1);
    const a = (await detail()).latestBackup.id as string;
    assert.equal((await detail()).latestVerification, null);
    assert.equal(await settle(await submit('/copies/' + a + '/verify')), 'SUCCESS');
    const good = (await detail()).latestVerification;
    assert.equal(good.copyId, a);
    const b = await backup(),
      c = await backup(),
      d = await backup(),
      e = await backup();
    await db
      .updateTable('service_protection_copies')
      .set({ created_at: time.created_at - 3 * 86_400_000 })
      .where('id', 'in', [a, b, c, d])
      .execute();
    // Queue cleanup first, then pin a copy and begin a drill before cleanup can claim any file.
    const cleanup = await submit('/cleanup');
    await operator
      .patch(path + '/copies/' + b + '/pin')
      .send({ pinned: true })
      .expect(200);
    const verifying = await submit('/copies/' + c + '/verify');
    await db
      .updateTable('tasks')
      .set({ available_at: Date.now() + 86_400_000 })
      .where('id', '=', verifying)
      .execute();
    verifyFailure = true;
    failRemove = true;
    assert.equal(await settle(cleanup), 'FAILED');
    await db.updateTable('tasks').set({ available_at: 0 }).where('id', '=', verifying).execute();
    assert.equal(await settle(verifying), 'FAILED');
    const reports = (await detail()).jobs;
    assert.equal(
      reports.find((j: { taskId: string }) => j.taskId === verifying).errorCode,
      'INTEGRITY_FAILED',
    );
    assert.equal((await detail()).latestVerification.taskId, good.taskId);
    assert.equal(
      (await detail()).copies.find((i: { id: string }) => i.id === d).status,
      'DELETING',
    );
    await operator.post(path + '/copies/' + d + '/verify').expect(409);
    await operator
      .patch(path + '/copies/' + d + '/pin')
      .send({ pinned: true })
      .expect(409);
    failRemove = false;
    // A historical, superseded host fingerprint shares the enrolled server ID
    // with a healthy copy. Authorize each actual deletion independently.
    const oldVault = await db
      .selectFrom('service_protection_copies')
      .select('vault_json')
      .where('id', '=', c)
      .executeTakeFirstOrThrow();
    const retired = JSON.parse(oldVault.vault_json) as BackupVault;
    retired.target.hostKeyFingerprint = 'f'.repeat(64);
    await db
      .updateTable('service_protection_copies')
      .set({ vault_json: JSON.stringify(retired), created_at: time.created_at - 4 * 86_400_000 })
      .where('id', '=', c)
      .execute();
    const mixedCleanup = await submit('/cleanup');
    assert.equal(await settle(mixedCleanup), 'FAILED');
    assert.ok(removable.includes(d));
    assert.ok(!removable.includes(c));
    assert.equal(
      (await detail()).copies.find((i: { id: string }) => i.id === c).status,
      'AVAILABLE',
    );
    assert.equal(
      (await detail()).jobs.find((i: { taskId: string }) => i.taskId === mixedCleanup).errorCode,
      'AUTHORIZATION_CHANGED',
    );
    // An older, denied copy must follow a newly eligible one on the next
    // bounded scan, regardless of their relative creation times.
    await operator
      .patch(path + '/copies/' + b + '/pin')
      .send({ pinned: false })
      .expect(200);
    const { removable: retentionCandidates } =
      await import('../modules/service-protection/service-protection-data.js');
    assert.deepEqual(
      (await retentionCandidates(db, svc, 1, Date.now())).map((row) => row.id),
      [b, c],
    );
    await operator
      .patch(path + '/copies/' + b + '/pin')
      .send({ pinned: true })
      .expect(200);
    await db.updateTable('service_protection_copies').set(oldVault).where('id', '=', c).execute();
    // A registered candidate must never authorize the pinned copy whose manifest it points to.
    const receipt = async (id: string) =>
      db
        .selectFrom('service_protection_copies')
        .select('physical_json')
        .where('id', '=', id)
        .executeTakeFirstOrThrow();
    const original = await receipt(c);
    await db
      .updateTable('service_protection_copies')
      .set(await receipt(b))
      .where('id', '=', c)
      .execute();
    const mismatch = await submit('/cleanup');
    assert.equal(await settle(mismatch), 'FAILED');
    const afterMismatch = await detail();
    assert.equal(
      afterMismatch.jobs.find((j: { taskId: string }) => j.taskId === mismatch).errorCode,
      'INTEGRITY_FAILED',
    );
    assert.equal(afterMismatch.copies.find((i: { id: string }) => i.id === c).status, 'AVAILABLE');
    assert.ok(!removable.includes(b));
    verifyFailure = false;
    const mismatchVerify = await submit('/copies/' + c + '/verify');
    assert.equal(await settle(mismatchVerify), 'FAILED');
    assert.equal(
      (await detail()).jobs.find((j: { taskId: string }) => j.taskId === mismatchVerify).errorCode,
      'INTEGRITY_FAILED',
    );
    await db.updateTable('service_protection_copies').set(original).where('id', '=', c).execute();
    assert.equal(await settle(await submit('/cleanup')), 'SUCCESS');
    assert.ok(removable.includes(d));
    assert.ok(!removable.includes(a) && !removable.includes(b) && !removable.includes(e));
    await viewer.get(path + '/copies?page=2').expect(200);
    await viewer.get(path + '/jobs?page=0').expect(400);
    await operator.post(path.replace(p, randomUUID()) + '/copies/' + e + '/verify').expect(404);
    // Old copies retain their directory after changing the default backup path
    // and authorizing a replacement SSH login on the same storage server.
    const rotated = (
      await api
        .post(base + '/credentials')
        .send({ name: 'rotated vault login', type: 'SSH_PASSWORD', secret: { password } })
        .expect(201)
    ).body.data.id;
    await db
      .updateTable('servers')
      .set({ credential_id: rotated })
      .where('id', '=', servers[1])
      .execute();
    await api
      .put(path)
      .send({
        ...config,
        expectedRevision: 1,
        cron: null,
        storage: { ...config.storage, directory: '/new-vault' },
      })
      .expect(200);
    verifyFailure = false;
    assert.equal(await settle(await submit('/copies/' + a + '/verify')), 'SUCCESS');
    failBackup = true;
    assert.equal(await settle(await submit('/backups')), 'FAILED');
    assert.equal((await detail()).latestBackup.id, e);
    assert.equal((await detail()).copies.length, 5);
    const revoked = await submit('/backups');
    const calls = backupCalls;
    await db
      .updateTable('credentials')
      .set({ status: 'DISABLED' })
      .where('id', '=', cred)
      .execute();
    assert.equal(await settle(revoked), 'FAILED');
    assert.equal(backupCalls, calls);
    assert.equal(
      (await detail()).jobs.find((j: { taskId: string }) => j.taskId === revoked).errorCode,
      'AUTHORIZATION_CHANGED',
    );
    const audit = await db.selectFrom('audit_logs').selectAll().execute();
    const tasks = await db
      .selectFrom('tasks')
      .select(['payload_json', 'error_summary'])
      .where('task_type', '=', 'SERVICE_PROTECTION')
      .execute();
    for (const secret of [password, marker])
      assert.ok(!JSON.stringify([audit, tasks]).includes(secret));
    assert.ok(audit.some((a) => a.action === 'service-protection.delete-copy'));
    assert.ok(audit.some((a) => a.action === 'service-protection.delete-copy-failed'));
    await db
      .updateTable('services')
      .set({ archived_at: Date.now() })
      .where('id', '=', svc)
      .execute();
    await operator.get(path).expect(404);
    await operator.post(path + '/backups').expect(404);
  } finally {
    await app.close();
    for (const [k, value] of Object.entries(previous)) {
      if (value === undefined) delete process.env[k];
      else process.env[k] = value;
    }
    t.after(() => rm(dir, { recursive: true, force: true }));
  }
}
test('SQLite service protection enforces scope, scheduling, revocation and retention locks', (t) =>
  exercise(t));
test(
  'PostgreSQL service protection enforces scope, scheduling, revocation and retention locks',
  { skip: !postgresTestUrl },
  (t) => withIsolatedPostgres(postgresTestUrl!, (url) => exercise(t, url)),
);
