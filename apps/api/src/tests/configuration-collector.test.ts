import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import BetterSqlite3 from 'better-sqlite3';
import { Kysely, SqliteDialect, sql } from 'kysely';
import { DatabaseService } from '../core/database/database.service';
import type { Database } from '../core/database/schema';
import { migrateConfigurationProbeLeases } from '../core/database/configuration-probe-leases';
import type { SshOptions, SshService, SshTarget } from '../infrastructure/ssh/ssh.service';
import { ConfigurationCollectorService } from '../modules/servers/configuration-collector.service';
import { sampleConfiguration } from '../modules/servers/configuration-comparison';
import {
  createPostgresService,
  postgresTestUrl,
  withIsolatedPostgres,
} from './helpers/isolated-postgres';

function target(id: string, nonce = 'one'): SshTarget {
  return {
    id,
    name: id,
    host: id,
    port: 22,
    username: 'test',
    credentialId: id,
    credentialNonce: nonce,
    hostKeyFingerprint: 'test-key',
  };
}
function latch() {
  let open!: () => void;
  const wait = new Promise<void>((resolve) => {
    open = resolve;
  });
  return { wait, open };
}
async function within<T>(work: Promise<T>, label: string) {
  let timer: NodeJS.Timeout | undefined;
  const deadline = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error('Timed out waiting for ' + label)), 8000);
  });
  try {
    return await Promise.race([work, deadline]);
  } finally {
    clearTimeout(timer);
  }
}
async function exercise(first: DatabaseService, second: DatabaseService) {
  const db = first.db;
  await sql`CREATE TABLE credentials (id text PRIMARY KEY, nonce text, type text, status text)`.execute(
    db,
  );
  await sql`CREATE TABLE servers (
    id text PRIMARY KEY, name text, host text, port integer, username text, host_key_fingerprint text,
    credential_id text, automatic_execution_credential_nonce text, is_active integer, docker_socket_path text)`.execute(
    db,
  );
  await migrateConfigurationProbeLeases(db);
  const [a, b, c] = ['a', 'b', 'c'].map((id) => target(id));
  for (const host of [a, b, c]) {
    await sql`INSERT INTO credentials VALUES (${host.id}, 'one', 'SSH_PASSWORD', 'ACTIVE')`.execute(
      db,
    );
    await sql`INSERT INTO servers VALUES (
      ${host.id}, ${host.name}, ${host.host}, ${host.port}, ${host.username},
      ${host.hostKeyFingerprint}, ${host.id}, 'one', 1, '/var/run/docker.sock')`.execute(db);
  }

  const started = latch(),
    release = latch(),
    free = latch();
  const bothBegan = latch();
  const calls: string[] = [];
  const activeHosts = new Set<string>();
  let peak = 0;
  let beforeRead: ((host: SshTarget, signal: AbortSignal) => Promise<void>) | undefined;
  const ssh = {
    async withDocker(host: SshTarget) {
      return { Version: host.credentialNonce };
    },
    async execute(host: SshTarget, _command: string, options: SshOptions) {
      assert.ok(!activeHosts.has(host.id), 'only one SSH probe may run on a host');
      activeHosts.add(host.id);
      calls.push(host.id);
      peak = Math.max(peak, activeHosts.size);
      if (beforeRead) await beforeRead(host, options.signal!);
      if (calls.length === 2) bothBegan.open();
      if (host.id === a.id && calls.length <= 2) {
        started.open();
        await within(release.wait, 'first SSH release');
      } else {
        await delay(20);
      }
      options.onData?.('kernel=6.1\narchitecture=x64\n', 'stdout');
      activeHosts.delete(host.id);
      return { exitCode: 0 };
    },
  } as unknown as SshService;
  const old = process.env.CONFIGURATION_SAMPLE_CONCURRENCY;
  process.env.CONFIGURATION_SAMPLE_CONCURRENCY = '2';
  const worker = new ConfigurationCollectorService(ssh, first);
  const api = new ConfigurationCollectorService(ssh, second);
  if (old === undefined) delete process.env.CONFIGURATION_SAMPLE_CONCURRENCY;
  else process.env.CONFIGURATION_SAMPLE_CONCURRENCY = old;

  const cycle = worker.cycle();
  try {
    const group1 = worker.collect([a], cycle);
    await within(Promise.race([group1, started.wait]), 'first SSH start');
    const otherProcess = api.collect([a, b, c]);
    await within(Promise.race([otherProcess, bothBegan.wait]), 'both SSH starts');
    assert.equal(new Set(calls).size, 2);
    release.open();
    const [[firstA], overlap] = await Promise.all([group1, otherProcess]);
    // A second scheduled group can reach this host after its SSH connection has closed.
    const [sameA] = await worker.collect([a], cycle);
    assert.deepEqual([sameA.sampledAt, overlap[0].sampledAt], [firstA.sampledAt, firstA.sampledAt]);
    assert.equal(calls.filter((id) => id === a.id).length, 1);
    assert.ok(peak <= 2);
    assert.deepEqual(
      overlap.map((s) => s.serverId),
      [a.id, b.id, c.id],
    );
    await db
      .updateTable('servers')
      .set({ docker_socket_path: '/run/user/1000/docker.sock' })
      .where('id', '=', a.id)
      .execute();
    assert.equal(
      (await worker.collect([a], cycle))[0].status,
      'UNAVAILABLE',
      'socket rotation invalidates the old sample',
    );
    await db
      .updateTable('servers')
      .set({ docker_socket_path: '/var/run/docker.sock' })
      .where('id', '=', a.id)
      .execute();
    await db.updateTable('credentials').set({ nonce: 'two' }).where('id', '=', a.id).execute();
    assert.equal(
      (await worker.collect([a], cycle))[0].status,
      'UNAVAILABLE',
      'changing SSH identity invalidates even a cycle-cached read',
    );
    const [changed] = await worker.collect([target(a.id, 'two')], cycle);
    assert.equal(changed.facts.docker, 'two');
    assert.equal(calls.filter((id) => id === a.id).length, 2);
    await db.updateTable('credentials').set({ nonce: 'one' }).where('id', '=', a.id).execute();
    await api.collect([a]);
    assert.equal(
      calls.filter((id) => id === a.id).length,
      3,
      'new manual cycle obtains current facts',
    );
    await db
      .updateTable('configuration_probe_hosts')
      .set({
        lease: randomUUID(),
        lease_until: Date.now() - 1,
        result_lease: null,
        sample_json: null,
      })
      .where('server_id', '=', a.id)
      .execute();
    assert.equal((await worker.collect([a]))[0].status, 'PARTIAL');
    assert.equal(
      calls.filter((id) => id === a.id).length,
      4,
      'a crashed worker does not block later sampling',
    );
    const active = await db
      .selectFrom('configuration_probe_hosts')
      .select('server_id')
      .where('lease', 'is not', null)
      .execute();
    assert.deepEqual(active, []);

    const occupied = latch();
    beforeRead = async () => {
      if (activeHosts.size === 2) occupied.open();
      await within(free.wait, 'open occupied SSH slots');
    };
    const full = worker.collect([a, b]);
    await within(Promise.race([occupied.wait, full]), 'full SSH budget');
    const callsToC = calls.filter((id) => id === c.id).length;
    const third = api.collect([c]);
    const revoked = api.collect([b], api.cycle(), { automatic: true });
    try {
      // Allow the other pool to try its budget while both slots are held.
      await delay(100);
      assert.deepEqual([...activeHosts].sort(), [a.id, b.id]);
      await db.updateTable('servers').set({ is_active: 0 }).where('id', '=', c.id).execute();
      await db
        .updateTable('servers')
        .set({ automatic_execution_credential_nonce: null })
        .where('id', '=', b.id)
        .execute();
    } finally {
      free.open();
    }
    assert.equal((await revoked)[0].status, 'UNAVAILABLE');
    const [, [disabled]] = await Promise.all([full, third]);
    assert.equal(disabled.status, 'UNAVAILABLE');
    assert.equal(
      calls.filter((id) => id === c.id).length,
      callsToC,
      'a disabled host queued for a manual run was never contacted',
    );
    await db.updateTable('servers').set({ is_active: 1 }).where('id', '=', c.id).execute();
    assert.equal(
      (await api.collect([b]))[0].status,
      'PARTIAL',
      'manual probes do not require automatic approval',
    );
    assert.equal(peak, 2, 'another process cannot create a third concurrent SSH connection');

    const blocking = latch();
    beforeRead = async (_host, signal) => {
      blocking.open();
      if (signal.aborted) return;
      await new Promise<void>((resolve) =>
        signal.addEventListener('abort', () => resolve(), { once: true }),
      );
    };
    const interrupted = worker.collect([a, b, c]);
    const rejection = assert.rejects(interrupted, /采集器正在停止/);
    await within(Promise.race([blocking.wait, interrupted]), 'SSH start before shutdown');
    await worker.onModuleDestroy();
    await rejection;
    assert.equal(
      (
        await db
          .selectFrom('configuration_probe_hosts')
          .select('lease')
          .where('lease', 'is not', null)
          .execute()
      ).length,
      0,
    );
  } finally {
    release.open();
    free.open();
    await Promise.all([worker.onModuleDestroy(), api.onModuleDestroy()]);
  }
}
test('SQLite independent collectors share leases, an overlapping result and a global SSH budget', async (t) => {
  const db = new Kysely<Database>({
    dialect: new SqliteDialect({ database: new BetterSqlite3(':memory:') }),
  });
  t.after(() => db.destroy());
  await exercise({ db } as DatabaseService, { db } as DatabaseService);
});
test(
  'PostgreSQL independent pools share configuration probe budgets and recover expired leases',
  { skip: !postgresTestUrl },
  async () => {
    await withIsolatedPostgres(postgresTestUrl!, async (url) => {
      const a = createPostgresService(url),
        b = createPostgresService(url);
      try {
        await exercise(a, b);
      } finally {
        await Promise.all([a.db.destroy(), b.db.destroy()]);
      }
    });
  },
);

test('a truncated SSH stream retains only bounded, complete, allowlisted fields', async () => {
  const host = target('host');
  const ssh = {
    async execute(_target: SshTarget, _command: string, options: SshOptions) {
      options.onData?.('secret=DO_NOT_STORE\narchitecture=arm64\nunknown=x\nkernel=part', 'stdout');
      options.onData?.('sensitive diagnostic', 'stderr');
      throw new Error('DO_NOT_STORE');
    },
  } as unknown as SshService;
  const sample = await sampleConfiguration(ssh, host);
  assert.deepEqual(sample.facts, { architecture: 'arm64' });
  assert.equal(sample.status, 'PARTIAL');
  assert.doesNotMatch(JSON.stringify(sample), /DO_NOT_STORE|diagnostic|unknown=x|kernel=part/);
});
