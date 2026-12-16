import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mock, test } from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { AddressProbesService } from '../modules/address-probes/address-probes.service';
import type { ProbeObservation } from '../modules/address-probes/address-probe.types';
import { saveServiceAddresses } from '../modules/projects/service-addresses';
import { projectAddressLinks, projectAddressDto } from '../modules/projects/project-card-data';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

const good: ProbeObservation = {
  status: 'UP',
  category: 'OK',
  httpStatus: 200,
  latencyMs: 12,
  certExpiresAt: null,
};

async function checkProbes(url?: string) {
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: ':memory:',
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  const { AppModule } = await import('../app.module.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { configureApp } = await import('../bootstrap.js');
  const m = await Test.createTestingModule({ imports: [AppModule] }).compile();
  const app = m.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  try {
    await app.init();
    const db = app.get(DatabaseService).db,
      store = app.get(AddressProbesService);
    const server = app.getHttpServer(),
      logged = request.agent(server),
      viewer = request.agent(server);
    await logged.post('/api/v1/auth/login').send({ username: 'root', password }).expect(201);
    const owner = await db
      .selectFrom('users')
      .select(['id', 'password_hash'])
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    const now = Date.now(),
      dates = { created_at: now, updated_at: now };
    await db
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'viewer',
        role: 'VIEWER',
        password_hash: owner.password_hash,
        ...dates,
      })
      .execute();
    await viewer.post('/api/v1/auth/login').send({ username: 'viewer', password }).expect(201);
    const project = randomUUID(),
      service = randomUUID();
    await db
      .insertInto('projects')
      .values({ id: project, name: 'project', slug: 'probe-prj', created_by: owner.id, ...dates })
      .execute();
    await db
      .insertInto('services')
      .values({
        id: service,
        project_id: project,
        name: 'service',
        slug: 'probe-service',
        ...dates,
      })
      .execute();
    const save = (input: object[]) =>
      db.transaction().execute((tx) => saveServiceAddresses(tx, service, input));
    const [a, b] = (
      await save([
        { name: 'public', url: 'http://site.invalid/a' },
        { name: 'docs', url: 'http://site.invalid/b' },
      ])
    ).addresses;
    const path = '/api/v1/service-addresses/' + a!.id + '/probe';
    const config = {
      enabled: true,
      serverId: null,
      intervalSeconds: 30,
      certificateWarningDays: 30,
      failureThreshold: 3,
      expectedRevision: 0,
    };
    await request(server).get(path).expect(401);
    await viewer.patch(path).send(config).expect(403);
    await logged
      .patch(path)
      .send({ ...config, serverId: randomUUID() })
      .expect(400);
    assert.equal((await viewer.get(path).expect(200)).body.data.summary, null);
    await logged
      .patch(path)
      .send({ ...config, expectedUrl: 'http://site.invalid/stale' })
      .expect(409);
    await logged.patch(path).send({ ...config, expectedUrl: a!.url }).expect(200);
    await logged
      .patch(path)
      .send({ ...config, enabled: false })
      .expect(409);
    const job = (await store.claim(4, now))[0]!;
    assert.equal(await store.authorize(job), true);
    assert.equal(await store.complete(job, good, now + 1), true);
    assert.equal(await store.complete(job, good, now + 2), false);
    const persisted = (await viewer.get(path).expect(200)).body.data;
    assert.equal(persisted.summary.status, 'UP');
    assert.equal(persisted.summary.lastSuccessAt, now + 1);
    assert.equal(persisted.summary.certExpiresAt, null);
    await save([b!, { ...a!, name: 'updated title' }]);
    assert.deepEqual((await viewer.get(path)).body.data, persisted);
    const cards = (await projectAddressLinks(db).where('service.id', '=', service).execute()).map(
      projectAddressDto,
    );
    assert.deepEqual(
      cards.map((c) => [c.name, c.probe?.status]),
      [
        ['docs', undefined],
        ['updated title', 'UP'],
      ],
    );
    const later = (await store.claim(1, now + 31_000))[0]!;
    await save([b!, { ...a!, url: 'http://site.invalid/changed' }]);
    assert.equal((await viewer.get(path)).body.data.summary.status, 'PENDING');
    await save([b!, a!]);
    assert.equal(
      await store.complete(
        later,
        { ...good, status: 'DOWN', category: 'HTTP', httpStatus: 503 },
        now + 31_001,
      ),
      false,
    );
    const revised = (await viewer.get(path)).body.data;
    assert.equal(revised.revision, persisted.revision + 2);
    assert.equal(revised.summary.checkedAt, null);
    const history = (await viewer.get(path + '/history').expect(200)).body.data;
    assert.equal(history.total, 1);
    assert.deepEqual(history.items, [persisted.summary]);

    const cred = (
      await logged
        .post('/api/v1/credentials')
        .send({ name: 'ssh', type: 'SSH_PASSWORD', secret: { password: 'fixture' } })
        .expect(201)
    ).body.data;
    const nonce = (
      await db
        .selectFrom('credentials')
        .select('nonce')
        .where('id', '=', cred.id)
        .executeTakeFirstOrThrow()
    ).nonce;
    const ssh = randomUUID();
    await db
      .insertInto('servers')
      .values({
        id: ssh,
        name: 'observer',
        host: 'observer.test',
        username: 'ops',
        credential_id: cred.id,
        automatic_execution_credential_nonce: nonce,
        host_key_fingerprint: 'a'.repeat(64),
        ...dates,
      })
      .execute();
    const { AddressProbeTransport } =
      await import('../modules/address-probes/address-probe-transport.service.js');
    const { setTimeout: pause } = await import('node:timers/promises');
    const transport = app.get(AddressProbeTransport);
    let release!: () => void;
    const hold = new Promise<void>((done) => {
      release = done;
    });
    const check = mock.method(transport, 'check', async (job: { serverId: string | null }) => {
      if (job.serverId) await hold;
      return job.serverId
        ? { ...good, status: 'UNKNOWN', category: 'LOCATION', httpStatus: null }
        : good;
    });
    const select = {
      url: revised.url,
      revision: revised.revision,
      manager: true,
      serverIds: [ssh],
    };
    const diagnostics = path + '/diagnostics';
    try {
      await viewer.post(diagnostics).send(select).expect(403);
      await logged
        .post(diagnostics)
        .send({ ...select, revision: 9999 })
        .expect(409);
      await logged
        .post(diagnostics)
        .send({ ...select, serverIds: [randomUUID()] })
        .expect(400);
      const run = (await logged.post(diagnostics).send(select).expect(201)).body.data;
      const read = async () => (await viewer.get(diagnostics).expect(200)).body.data[0];
      // Transport calls can start before their database transactions commit.
      const waitForReceipt = async (location: string) => {
        for (let i = 0; i < 100; i++) {
          const report = await read();
          assert.equal(report.id, run.reportId);
          if (
            check.mock.callCount() === 2 &&
            report.locations.find((l: { id: string }) => l.id === location)?.result
          )
            return report;
          await pause(10);
        }
        assert.fail(`Missing diagnostic receipt for ${location}`);
      };
      const partial = await waitForReceipt('manager');
      assert.equal(
        partial.locations.find((l: { id: string }) => l.id === 'manager').result.httpStatus,
        200,
      );
      assert.equal(partial.locations.find((l: { id: string }) => l.id === ssh).result, null);
      release();
      const final = await waitForReceipt(ssh);
      assert.ok(final.locations.every((l: { result: unknown }) => l.result));
      assert.equal(
        final.locations.find((l: { id: string }) => l.id === ssh).result.category,
        'LOCATION',
      );
      assert.deepEqual((await viewer.get(path)).body.data, revised);
      assert.deepEqual(await read(), final);
      assert.equal(check.mock.callCount(), 2);
    } finally {
      release();
      check.mock.restore();
    }
    // Both remote locations go through the regular SSH transport and receipt parser.
    const second = randomUUID();
    await db
      .insertInto('servers')
      .values({
        id: second,
        name: 'DNS observer',
        host: 'dns.test',
        username: 'ops',
        credential_id: cred.id,
        automatic_execution_credential_nonce: nonce,
        host_key_fingerprint: 'b'.repeat(64),
        ...dates,
      })
      .execute();
    const { SshService } = await import('../infrastructure/ssh/ssh.service.js');
    const third = (await save([a!, b!, { name: 'Orders', url: 'https://orders.invalid/health' }]))
      .addresses[2]!;
    let unblock!: () => void;
    const barrier = new Promise<void>((resolve) => {
      unblock = resolve;
    });
    let held = false;
    const sshCheck = mock.method(app.get(SshService), 'execute', async (host: { id: string }) => {
      if (held) await barrier;
      const ok = host.id === ssh;
      return {
        exitCode: 0,
        stdout: JSON.stringify({
          status: ok ? 'UP' : 'DOWN',
          category: ok ? 'OK' : 'NETWORK',
          httpStatus: ok ? 200 : null,
          latencyMs: 4,
          certExpiresAt: null,
          trace: {
            addresses: ok ? ['10.0.0.1'] : [],
            connectedIp: ok ? '10.0.0.1' : null,
            stage: ok ? null : 'DNS',
            durations: ok ? { DNS: 1, TCP: 1, TLS: 1, HTTP: 1 } : { DNS: 4 },
          },
        }),
      };
    });
    try {
      const endpoint = '/api/v1/service-addresses/' + third.id + '/probe/diagnostics';
      const payload = { manager: false, serverIds: [ssh, second], url: third.url, revision: 0 };
      const waitFor = async (id: string) => {
        for (let i = 0; i < 100; i++) {
          const rows = (await viewer.get(endpoint).expect(200)).body.data;
          const report = rows.find((r: { id: string }) => r.id === id);
          if (report?.locations.every((l: { checkedAt: number | null }) => l.checkedAt !== null))
            return report;
          await pause(10);
        }
        assert.fail('diagnostics did not complete');
      };
      const first = (await logged.post(endpoint).send(payload).expect(201)).body.data;
      const done = await waitFor(first.reportId);
      assert.equal(done.locations.find((l: { id: string }) => l.id === ssh).result.httpStatus, 200);
      assert.equal(done.locations.find((l: { id: string }) => l.id === second).result.stage, 'DNS');
      held = true;
      const next = (await logged.post(endpoint).send(payload).expect(201)).body.data;
      for (let i = 0; i < 100 && sshCheck.mock.callCount() < 4; i++) await pause(10);
      assert.equal(sshCheck.mock.callCount(), 4);
      await save([a!, b!, { ...third, url: 'https://orders.invalid/updated' }]);
      await save([a!, b!, third]);
      unblock();
      const old = await waitFor(next.reportId);
      assert.ok(
        old.locations.every(
          (l: { discarded: boolean; result: unknown }) => l.discarded && l.result === null,
        ),
      );
      await logged.post(endpoint).send(payload).expect(409);
    } finally {
      unblock();
      sshCheck.mock.restore();
    }
    await store.configure(
      a!.id,
      { ...config, serverId: ssh, expectedRevision: revised.revision },
      owner.id,
    );
    await store.configure(b!.id, { ...config, serverId: ssh }, owner.id);
    const simultaneous = await Promise.all([
      store.claim(4, now + 32_000),
      store.claim(4, now + 32_000),
    ]);
    const remote = simultaneous.flat();
    assert.equal(remote.length, 1, 'two workers share the same SSH observer budget');
    const claimed = remote[0]!;
    assert.equal(claimed.target?.id, ssh);
    // Authorization is checked both before SSH and on publication if revoked midflight.
    await db
      .updateTable('servers')
      .set({ automatic_execution_credential_nonce: null })
      .where('id', '=', ssh)
      .execute();
    assert.equal(await store.authorize(claimed), false);
    assert.equal(await store.complete(claimed, good, now + 32_001), true);
    assert.equal((await store.get(claimed.addressId)).summary?.category, 'LOCATION');

    // Observing an address bound to a host follows its resolved URL and discards late observations.
    const binding = { serverId: ssh, protocol: 'http', port: 8080 };
    await save([{ id: a!.id, name: 'Bound', binding }, b!]);
    const bound = await store.get(a!.id);
    assert.equal(bound.url, 'http://observer.test:8080/');
    const pending = await store.configure(
      a!.id,
      { ...config, serverId: null, expectedRevision: bound.revision },
      owner.id,
    );
    await store.configure(
      b!.id,
      { ...config, enabled: false, expectedRevision: (await store.get(b!.id)).revision },
      owner.id,
    );
    const beforeChange = (await store.claim(1, now + 33_000))[0]!;
    const { ServersService } = await import('../modules/servers/servers.service.js');
    const { offerHostKey } = await import('../modules/servers/host-key-acceptance.js');
    const servers = app.get(ServersService);
    const moveHost = async (host: string) => {
      const previous = await servers.get(ssh);
      const offer = await offerHostKey(
        db,
        { host, port: 22, userId: owner.id, fingerprint: 'b'.repeat(64) },
        previous,
      );
      await servers.update(
        ssh,
        {
          name: 'observer',
          host,
          port: 22,
          username: 'ops',
          credentialId: cred.id,
          hostKeyAcceptanceToken: offer.acceptanceToken,
        },
        owner.id,
      );
    };
    await moveHost('changed.test');
    assert.equal((await store.get(a!.id)).url, 'http://changed.test:8080/');
    await moveHost('observer.test');
    assert.equal(await store.complete(beforeChange, good, now + 33_001), false);
    assert.equal((await store.get(a!.id)).revision, pending.revision + 2);
    const active = (await store.claim(1, now + 34_000))[0]!;
    await db.updateTable('services').set({ archived_at: now }).where('id', '=', service).execute();
    assert.equal(await store.complete(active, good, now + 34_001), false);
    assert.deepEqual(await store.claim(4, now + 35_000), []);
    await viewer.get(path).expect(404);
    await db.updateTable('services').set({ archived_at: null }).where('id', '=', service).execute();
    await db.updateTable('projects').set({ deleted_at: now }).where('id', '=', project).execute();
    await viewer.get(path).expect(404);
    assert.deepEqual(await store.claim(1, now + 90_000), []);
    await db.updateTable('projects').set({ deleted_at: null }).where('id', '=', project).execute();

    // Force a backlog: each sweep has a hard row budget, including when no probes run.
    for (let batch = 0; batch < 6; batch++) {
      const rows = Array.from({ length: batch === 5 ? 1 : 100 }, () => ({
        id: randomUUID(),
        address_id: a!.id,
        revision: 1,
        checked_at: now,
        sample_json: JSON.stringify(persisted.summary),
      }));
      await db.insertInto('address_probe_samples').values(rows).execute();
    }
    const count = async () =>
      Number(
        (
          await db
            .selectFrom('address_probe_samples')
            .select((eb) => eb.fn.countAll<number>().as('n'))
            .executeTakeFirstOrThrow()
        ).n,
      );
    const beforePrune = await count();
    const sweepAt = now + 31 * 86400_000;
    await store.claim(0, sweepAt);
    assert.equal(await count(), beforePrune - 500);
    await store.claim(0, sweepAt + 5_001);
    assert.equal((await store.history(a!.id, 1)).total, 0);
    await save([b!]);
    await viewer.get(path + '/history').expect(404);
    const replacement = (await save([b!, { name: 'Bound', binding }])).addresses[1]!;
    assert.notEqual(replacement.id, a!.id);
    assert.equal((await store.get(replacement.id)).revision, 0);
  } finally {
    await app.close();
  }
}
test('SQLite address checks fence stale leases, share observation slots and preserve versioned history', () =>
  checkProbes());
test(
  'PostgreSQL address checks fence stale leases, share observation slots and preserve versioned history',
  { skip: !postgresTestUrl },
  () => withIsolatedPostgres(postgresTestUrl!, (url) => checkProbes(url)),
);
