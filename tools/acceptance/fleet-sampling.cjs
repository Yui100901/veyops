// Run after npm run compat:build with NODE_PATH=apps/api/node_modules: node --test tools/acceptance/fleet-sampling.cjs
const assert = require('node:assert/strict');
const { setImmediate: checkpoint } = require('node:timers/promises');
const { test } = require('node:test');
require('reflect-metadata');
const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
const {
  ServiceMonitorObservations,
} = require('../../apps/api/dist/modules/service-logs/service-monitor-observations.service');
const {
  ServiceLogsService,
} = require('../../apps/api/dist/modules/service-logs/service-logs.service');

const sshLatencyMs = 50;
const startTime = Date.UTC(2026, 0, 1);

function name(index) {
  return 'fixture-' + String(index).padStart(3, '0');
}

async function addLocation(db, id, serverId, unit) {
  await db
    .insertInto('service_monitors')
    .values({
      id,
      name: id,
      project_id: null,
      service_id: null,
      revision: 1,
      runtime_name: null,
    })
    .execute();
  await db
    .insertInto('service_log_sources')
    .values({
      id,
      monitor_id: id,
      project_id: null,
      service_id: null,
      server_id: serverId,
      type: 'SYSTEMD',
      enabled: 1,
      monitor_enabled: 1,
      alerts_enabled: 0,
      selector_json: JSON.stringify({ kind: 'SYSTEMD_UNIT', unit }),
      removed_at: null,
      read_from: startTime,
      next_at: 0,
      lease: null,
      lease_until: 0,
      attempted_at: null,
      succeeded_at: null,
      error: null,
    })
    .execute();
}

async function fixture(t, count) {
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = ':memory:';
  const store = new DatabaseService();
  await store.onModuleInit();
  t.after(() => store.onApplicationShutdown());
  await store.db.transaction().execute(async (tx) => {
    for (let index = 0; index < count; index++) {
      const id = name(index);
      await tx
        .insertInto('servers')
        .values({
          id,
          name: id,
          host: id,
          username: 'ops',
          created_at: startTime,
          updated_at: startTime,
        })
        .execute();
      await addLocation(tx, id, id, 'fixture.service');
    }
  });
  const clock = t.mock.timers;
  clock.enable({ apis: ['Date', 'setInterval', 'setTimeout'], now: startTime });
  async function advance(ms) {
    for (let elapsed = 0; elapsed < ms; elapsed += sshLatencyMs) {
      clock.tick(sshLatencyMs);
      await checkpoint(); // Allow the real database work to settle between SSH completions.
    }
  }
  return { store, advance };
}

function measurements() {
  return { active: 0, peak: 0, hostPeak: 0, byHost: new Map(), stamps: new Map() };
}

function transport() {
  const status = measurements(),
    logs = measurements();
  let holdHost, release;
  const cursorReads = new Set();
  const ssh = {
    async execute(target, command, options) {
      const journal = command.includes('journalctl');
      const logCheck = command.includes('--property=LoadState --value');
      const lane = journal || logCheck ? logs : status;
      const id = target.id;
      lane.peak = Math.max(lane.peak, ++lane.active);
      const onHost = (lane.byHost.get(id) || 0) + 1;
      lane.byHost.set(id, onHost);
      lane.hostPeak = Math.max(lane.hostPeak, onHost);
      try {
        if (id === holdHost) await release.promise;
        await new Promise((resolve) => setTimeout(resolve, sshLatencyMs));
        options.signal.throwIfAborted();
        if (!logCheck) {
          const stamps = lane.stamps.get(id) || [];
          stamps.push(Date.now());
          lane.stamps.set(id, stamps);
        }
        if (journal) {
          if (command.includes('--after-cursor')) {
            cursorReads.add(id);
            return { exitCode: 0, stdout: '' };
          }
          return {
            exitCode: 0,
            stdout:
              JSON.stringify({
                __CURSOR: 'cursor-1',
                __REALTIME_TIMESTAMP: String(Date.now() * 1000),
                MESSAGE: 'ready',
              }) + '\n',
          };
        }
        return {
          exitCode: 0,
          stdout: logCheck ? 'loaded' : 'LoadState=loaded\nActiveState=active\nSubState=running',
        };
      } finally {
        lane.active--;
        lane.byHost.set(id, lane.byHost.get(id) - 1);
      }
    },
  };
  return {
    ssh,
    status,
    logs,
    cursorReads,
    block(id) {
      holdHost = id;
      release = Promise.withResolvers();
    },
    unblock() {
      holdHost = undefined;
      release?.resolve();
    },
  };
}

function samplers(store, ssh) {
  const servers = { get: async (id) => ({ id }) };
  return {
    status: new ServiceMonitorObservations(store, ssh, servers),
    logs: new ServiceLogsService(store, ssh, servers, {}, { record: async () => {} }),
  };
}

async function stop(sampling, advance) {
  const stopped = Promise.all([sampling.status.onModuleDestroy(), sampling.logs.onModuleDestroy()]);
  await advance(200);
  await stopped;
}

function cadence(lane, expectedHosts) {
  assert.equal(lane.stamps.size, expectedHosts);
  const intervals = [];
  for (const stamps of lane.stamps.values()) {
    assert.ok(stamps.length >= 2, 'every host must complete at least two samples');
    for (let i = 1; i < stamps.length; i++) intervals.push(stamps[i] - stamps[i - 1]);
  }
  intervals.sort((a, b) => a - b);
  const percentile = (q) => intervals[Math.ceil(intervals.length * q) - 1];
  return {
    intervals: intervals.length,
    p50Ms: percentile(0.5),
    p95Ms: percentile(0.95),
    maxMs: intervals.at(-1),
    peakSsh: lane.peak,
    peakPerHost: lane.hostPeak,
  };
}

test('100 hosts keep status samples fresh with bounded SSH and resumable journal cursors', async (t) => {
  const { store, advance } = await fixture(t, 100);
  const remote = transport();
  const sampling = samplers(store, remote.ssh);
  sampling.status.start();
  sampling.logs.start();
  try {
    // Even the previous two-log-sources-per-five-seconds implementation completes two visits here.
    await advance(510_000);
  } finally {
    await stop(sampling, advance);
  }
  const status = cadence(remote.status, 100),
    logs = cadence(remote.logs, 100);
  t.diagnostic(JSON.stringify({ hosts: 100, sshLatencyMs, status, logs }));
  assert.ok(status.p95Ms <= 45_000, 'status p95 must be within 45 seconds');
  assert.ok(status.peakSsh <= 4 && logs.peakSsh <= 3);
  assert.equal(remote.cursorReads.size, 100);

  const restarted = samplers(store, remote.ssh);
  remote.cursorReads.clear();
  try {
    restarted.logs.start();
    await advance(95_000); // Also allow any work interrupted by shutdown to leave backoff.
    assert.equal(remote.cursorReads.size, 100, 'new collector resumes every durable cursor');
    const entries = await store.db.selectFrom('service_log_entries').select('id').execute();
    assert.equal(entries.length, 100);
  } finally {
    await stop(restarted, advance);
  }
});

test('a blocked host and overlapping manual checks leave room for other hosts', async (t) => {
  const { store, advance } = await fixture(t, 16);
  const remote = transport();
  const slow = name(0),
    fast = name(15);
  await addLocation(store.db, 'fixture-000-extra', slow, 'alternate.service');
  const sampling = samplers(store, remote.ssh);
  remote.block(slow);
  const scans = [sampling.status.tick(), sampling.logs.tick()];
  await checkpoint();
  const manual = [];
  for (const monitor of [slow, slow, 'fixture-000-extra', name(10), name(11)]) {
    manual.push(sampling.status.refresh(monitor));
    manual.push(sampling.logs.refresh(null, monitor, undefined, 'operator'));
  }
  try {
    await advance(6000);
    assert.ok(
      remote.status.stamps.has(fast) && remote.logs.stamps.has(fast),
      'the last healthy host must finish before the slow host is released',
    );
    assert.ok(remote.status.peak <= 4 && remote.logs.peak <= 3);
    assert.equal(remote.status.hostPeak, 1);
    assert.equal(remote.logs.hostPeak, 1);
  } finally {
    remote.unblock();
    await advance(2000);
    await stop(sampling, advance);
    await Promise.all([...scans, ...manual]);
  }
  // The two locations on the slow host were also requested manually while background work ran.
  assert.equal(remote.status.stamps.get(slow)?.length, 2);
  assert.equal(remote.logs.stamps.get(slow)?.length, 2);
});
