import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { SshService, type SshOptions, type SshTarget } from '../infrastructure/ssh/ssh.service';
import { ConfigurationCollectorService } from '../modules/servers/configuration-collector.service';
import { ConfigurationInspectionsService } from '../modules/servers/configuration-inspections.service';
import { ConfigurationSchedulerService } from '../modules/servers/configuration-scheduler.service';
import { configurationProbe } from '../modules/servers/configuration-comparison';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

type Host = {
  serverId: string;
  status: string;
  sampledAt: number;
  lastSuccessfulAt: number | null;
  fields: {
    key: string;
    expected: string | null;
    actual: string | null;
    previous: string | null;
    status: string;
    changed: boolean;
    firstDifferentAt: number | null;
  }[];
};

type Report = {
  id: string;
  baselineVersion: number | null;
  source: string;
  hosts: Host[];
  counts: Record<'MATCH' | 'UNKNOWN' | 'DRIFT', number>;
};

async function checkInspections(url?: string) {
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const changedHost = new Set<string>();
  const offline = new Set<string>();
  const calls: string[] = [];
  const ssh = {
    async withDocker(target: SshTarget) {
      if (offline.has(target.id)) throw Error('offline');
      return { Version: changedHost.has(target.id) ? '28.1' : '27.0' };
    },
    async execute(target: SshTarget, command: string, options: SshOptions) {
      assert.equal(command, configurationProbe);
      calls.push(target.id);
      if (offline.has(target.id)) throw new Error('private SSH diagnostic');
      options.onData?.('kernel=6.1\narchitecture=x86_64\n', 'stdout');
      return { exitCode: 0 };
    },
  };
  const module = await Test.createTestingModule({ imports: [AppModule] })
    .overrideProvider(SshService)
    .useValue(ssh)
    .compile();
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db;
    const server = app.getHttpServer();
    const admin = request.agent(server);
    const operator = request.agent(server);
    const viewer = request.agent(server);
    const api = '/api/v1';
    const path = api + '/configuration-inspections';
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
    for (const role of ['VIEWER', 'OPERATOR'] as const) {
      await db
        .insertInto('users')
        .values({ id: randomUUID(), username: role, role, ...root, ...times })
        .execute();
      await (role === 'VIEWER' ? viewer : operator)
        .post(api + '/auth/login')
        .send({ username: role, password })
        .expect(201);
    }
    const secret = randomBytes(16).toString('hex');
    const credential = (
      await admin
        .post(api + '/credentials')
        .send({ name: 'inspection-fixture', type: 'SSH_PASSWORD', secret: { password: secret } })
        .expect(201)
    ).body.data;
    const ids = Array.from({ length: 3 }, () => randomUUID());
    await db
      .insertInto('servers')
      .values(
        ids.map((id, index) => ({
          id,
          name: 'config-' + index,
          host: 'fixture-' + index + '.test',
          username: 'ops',
          host_key_fingerprint: 'a'.repeat(64),
          credential_id: credential.id,
          ...times,
        })),
      )
      .execute();
    const [first, second, third] = ids as [string, string, string];
    const group = (
      await admin
        .post(api + '/server-groups')
        .send({ name: 'Production', serverIds: ids })
        .expect(201)
    ).body.data.id;
    const fields = ['kernel', 'docker'];
    const input = { groupId: group, fields, referenceServerId: first };
    const host = (report: Report, id: string) => {
      const match = report.hosts.find((entry) => entry.serverId === id);
      assert.ok(match);
      return match;
    };
    const field = (entry: Host, key: string) => {
      const match = entry.fields.find((item) => item.key === key);
      assert.ok(match);
      return match;
    };
    const inspect = async (input: object): Promise<Report> =>
      (await operator.post(path).send(input).expect(201)).body.data;
    await request(server).get(path).expect(401);
    await viewer.get(path).expect(200);
    await viewer.post(path).send(input).expect(403);
    await operator
      .post(path)
      .send({ ...input, serverIds: ids })
      .expect(400);
    assert.equal(calls.length, 0);

    const initial = await inspect(input);
    assert.deepEqual(initial.counts, { MATCH: 3, DRIFT: 0, UNKNOWN: 0 });
    const confirmPath = path + '/baselines/' + group;
    const confirmation = {
      reportId: initial.id,
      referenceServerId: first,
      fields,
      expectedVersion: 0,
      confirmed: true,
      intervalMinutes: null,
    };
    await viewer.post(confirmPath).send(confirmation).expect(403);
    await operator
      .post(confirmPath)
      .send({ ...confirmation, confirmed: false })
      .expect(400);
    const firstVersion = (await operator.post(confirmPath).send(confirmation).expect(201)).body
      .data;
    assert.equal(firstVersion.version, 1);
    await operator.post(confirmPath).send(confirmation).expect(409);

    changedHost.add(second);
    offline.add(third);
    const drift = await inspect({ groupId: group });
    assert.equal(drift.source, 'MANUAL');
    assert.equal(drift.baselineVersion, 1);
    assert.deepEqual(drift.counts, { MATCH: 1, DRIFT: 1, UNKNOWN: 1 });
    const difference = field(host(drift, second), 'docker');
    assert.deepEqual(
      [difference.expected, difference.actual, difference.previous, difference.changed],
      ['27.0', '28.1', '27.0', true],
    );
    assert.ok(difference.firstDifferentAt);
    assert.equal(field(host(drift, second), 'kernel').status, 'EQUAL');
    assert.equal(field(host(drift, third), 'docker').actual, null);
    assert.equal(field(host(drift, third), 'docker').previous, '27.0');
    assert.equal(host(drift, third).lastSuccessfulAt, host(initial, third).sampledAt);
    const otherReference = await inspect({ groupId: group, fields, referenceServerId: second });
    assert.equal(field(host(otherReference, second), 'docker').status, 'EQUAL');
    const repeat = await inspect({ groupId: group });
    const repeatedField = field(host(repeat, second), 'docker');
    assert.equal(repeatedField.changed, false);
    assert.equal(repeatedField.firstDifferentAt, difference.firstDifferentAt);

    const beforeManual = calls.length;
    const manual = await inspect({ serverIds: [second, first], fields, referenceServerId: second });
    assert.deepEqual([...calls.slice(beforeManual)].sort(), [first, second].sort());
    assert.deepEqual(manual.hosts.map((row) => row.serverId).sort(), [first, second].sort());
    assert.equal(field(host(manual, first), 'docker').expected, '28.1');
    const version2 = (
      await operator
        .post(confirmPath)
        .send({
          ...confirmation,
          expectedVersion: 1,
          referenceServerId: second,
          reportId: drift.id,
        })
        .expect(201)
    ).body.data;
    assert.equal(version2.version, 2);
    assert.equal(version2.values.docker, '28.1');

    const old = (await viewer.get(path + '/' + drift.id).expect(200)).body.data;
    assert.deepEqual(old, drift);
    const exported = await viewer.get(path + '/' + drift.id + '/export').expect(200);
    assert.match(exported.headers['content-disposition'], /attachment/i);
    const serialized = exported.text || JSON.stringify(exported.body);
    assert.equal(JSON.parse(serialized).baselineVersion, 1);
    for (const hidden of ['private SSH diagnostic', secret])
      assert.equal(serialized.includes(hidden), false);
    const groupReports = (await viewer.get(path).query({ groupId: group, page: 1 }).expect(200))
      .body.data;
    assert.ok(groupReports.items.some((item: Report) => item.id === drift.id));
    assert.ok(groupReports.items.every((item: Report) => item.id !== manual.id));
    const latest = await inspect({ groupId: group });
    assert.equal(latest.baselineVersion, 2);
    assert.equal(host(latest, first).status, 'DRIFT');
    assert.equal(host(latest, second).status, 'MATCH');

    // Two due groups overlap. Only the first two hosts allow unattended reads.
    // Separate scheduler instances compete for this tick, as in an API + worker deployment.
    const overlap = (
      await admin
        .post(api + '/server-groups')
        .send({ name: 'Overlap', serverIds: [first, third] })
        .expect(201)
    ).body.data.id;
    const overlapInitial = await inspect({ groupId: overlap, referenceServerId: first, fields });
    await operator
      .post(path + '/baselines/' + overlap)
      .send({
        ...confirmation,
        reportId: overlapInitial.id,
        intervalMinutes: 1,
      })
      .expect(201);
    const cadencePath = confirmPath + '/schedule';
    const enable = { expectedVersion: 2, expectedIntervalMinutes: null, intervalMinutes: 1 };
    await viewer.patch(cadencePath).send(enable).expect(403);
    await operator.patch(cadencePath).send(enable).expect(200);
    await operator
      .patch(cadencePath)
      .send({ ...enable, intervalMinutes: 10 })
      .expect(409);
    const { nonce } = await db
      .selectFrom('credentials')
      .select('nonce')
      .where('id', '=', credential.id)
      .executeTakeFirstOrThrow();
    await db
      .updateTable('servers')
      .set({ automatic_execution_credential_nonce: nonce })
      .where('id', 'in', [first, second])
      .execute();
    const beforeTick = calls.length;
    const scheduler = app.get(ConfigurationSchedulerService);
    const peer = new ConfigurationSchedulerService(
      app.get(ConfigurationInspectionsService),
      app.get(ConfigurationCollectorService),
    );
    const tick = Date.now() + 65_000;
    await Promise.all([scheduler.tick(tick), peer.tick(tick)]);
    await scheduler.tick(tick);
    assert.deepEqual([...calls.slice(beforeTick)].sort(), [first, second].sort());
    for (const groupId of [group, overlap]) {
      const list = (await viewer.get(path).query({ groupId }).expect(200)).body.data
        .items as Report[];
      const scheduled = list.filter((entry) => entry.source === 'SCHEDULED');
      assert.equal(scheduled.length, 1);
      const full: Report = (await viewer.get(path + '/' + scheduled[0]!.id).expect(200)).body.data;
      assert.equal(host(full, third).status, 'UNKNOWN');
    }
    offline.add(first);
    offline.add(second);
    const beforePause = calls.length;
    await operator
      .patch(cadencePath)
      .send({ expectedVersion: 2, expectedIntervalMinutes: 1, intervalMinutes: null })
      .expect(200);
    await operator
      .patch(path + '/baselines/' + overlap + '/schedule')
      .send({ expectedVersion: 1, expectedIntervalMinutes: 1, intervalMinutes: null })
      .expect(200);
    await scheduler.tick(tick + 60_000);
    assert.equal(calls.length, beforePause);
  } finally {
    await app.close();
  }
}

test('SQLite records group and custom inspections and preserves approved versions during drift and outages', () =>
  checkInspections());
test(
  'PostgreSQL records group and custom inspections and preserves approved versions during drift and outages',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, (url) => checkInspections(url)),
);
