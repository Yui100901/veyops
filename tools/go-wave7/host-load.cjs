const assert = require('node:assert/strict');
const { createHash, randomUUID } = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { mkdir, readFile, writeFile } = require('node:fs/promises');
const { dirname } = require('node:path');
const os = require('node:os');
const { setTimeout: delay } = require('node:timers/promises');

function percentile(values, fraction) {
  return [...values].sort((a, b) => a - b)[Math.ceil(values.length * fraction) - 1];
}

// Linux CI includes both the JS fixture/API and the Go child when present.
async function processSnapshot(pid) {
  const [stat, status] = await Promise.all([
    readFile('/proc/' + pid + '/stat', 'utf8'),
    readFile('/proc/' + pid + '/status', 'utf8'),
  ]);
  const fields = stat
    .slice(stat.lastIndexOf(')') + 2)
    .trim()
    .split(/\s+/);
  const rssKiB = /^VmRSS:\s+(\d+) kB$/m.exec(status);
  assert.ok(rssKiB, 'missing resident memory sample for pid ' + pid);
  return { cpuTicks: Number(fields[11]) + Number(fields[12]), rssBytes: Number(rssKiB[1]) * 1024 };
}

async function measureHostLoad({ db, app, secret, cookie, servers, dispatched, output, driver }) {
  const { withLoadHost } = require('./load-fixture.cjs');
  assert.ok(output, 'Specify an output JSON path');
  const { TaskWorkerService } = require('../../apps/api/dist/modules/tasks/task-worker.service');
  const rounds = [];
  const ticksPerSecond =
    process.platform === 'linux'
      ? Number(execFileSync('getconf', ['CLK_TCK'], { encoding: 'utf8' }).trim())
      : null;
  async function resources(child) {
    if (!ticksPerSecond) return null;
    const pids = child ? [process.pid, child.pid] : [process.pid];
    const snapshots = await Promise.all(pids.map(processSnapshot));
    return {
      cpuTicks: snapshots.reduce((sum, p) => sum + p.cpuTicks, 0),
      rssBytes: snapshots.reduce((sum, p) => sum + p.rssBytes, 0),
    };
  }
  async function sample(owner, { origin, db, servers, cookie, child }, count, round) {
    async function post(path, body) {
      const response = await fetch(origin + '/api/v1/commands/' + path, {
        method: 'POST',
        headers: { cookie, 'content-type': 'application/json' },
        body: JSON.stringify(body),
      });
      const result = await response.json();
      assert.ok(response.ok, path + ' ' + JSON.stringify(result));
      return result.data;
    }
    const selected = servers.slice(0, count);
    const serverIds = selected.map((s) => s.id);
    const { targetHash } = await post('preview', { serverIds });
    const offset = dispatched.length;
    const confirmationId = randomUUID();
    const before = await resources(child);
    const { id } = await post('execute', {
      serverIds,
      command: 'fixture-output',
      confirmed: true,
      expectedTargetHash: targetHash,
      maxParallel: 10,
      confirmationId,
    });
    const deadline = Date.now() + 90000;
    let task;
    do {
      task = await db
        .selectFrom('tasks')
        .select(['status', 'created_at', 'started_at', 'finished_at'])
        .where('id', '=', id)
        .executeTakeFirstOrThrow();
      if (task.finished_at != null) break;
      await delay(60);
    } while (Date.now() < deadline);
    const after = await resources(child);
    assert.equal(task.status, 'SUCCESS', owner + ' ' + id + ' (' + count + ' hosts)');
    const targets = await db
      .selectFrom('task_targets')
      .select(['server_id', 'status', 'exit_code', 'started_at', 'finished_at'])
      .where('task_id', '=', id)
      .execute();
    assert.deepEqual(targets.map((t) => t.server_id).sort(), [...serverIds].sort());
    assert.deepEqual(
      dispatched
        .slice(offset)
        .map(([host, cmd]) => {
          assert.equal(cmd, 'fixture-output');
          return host;
        })
        .sort(),
      selected.map((s) => s.username).sort(),
    );
    assert.ok(
      task.started_at != null &&
        task.finished_at >= task.started_at &&
        task.started_at >= task.created_at,
    );
    const latency = targets.map((t) => {
      assert.equal(t.status, 'SUCCESS');
      assert.equal(t.exit_code, 0);
      assert.ok(
        t.started_at != null &&
          t.finished_at != null &&
          t.finished_at >= t.started_at &&
          t.started_at >= task.created_at,
      );
      return t.finished_at - task.created_at;
    });
    const elapsed = task.finished_at - task.created_at;
    const queueMs = task.started_at - task.created_at;
    const targetP95 = percentile(latency, 0.95);
    return {
      owner,
      count,
      round,
      taskId: id,
      confirmationId,
      resources:
        before && after
          ? {
              cpuMs: ((after.cpuTicks - before.cpuTicks) * 1000) / ticksPerSecond,
              rssBeforeBytes: before.rssBytes,
              rssAfterBytes: after.rssBytes,
            }
          : null,
      queueMs,
      claimedToTargetP95Ms: targetP95 - queueMs,
      endToEndMs: elapsed,
      targetsPerSecond: (count * 1000) / Math.max(1, elapsed),
      targetLatencyMs: {
        p50: percentile(latency, 0.5),
        p95: targetP95,
        p99: percentile(latency, 0.99),
      },
    };
  }
  async function measure(owner, ctx) {
    await sample(owner, ctx, 1, 0);
    for (let round = 1; round <= 3; round++)
      for (const count of [1, 10, 50]) rounds.push(await sample(owner, ctx, count, round));
  }
  await withLoadHost(driver, async (ctx) => {
    const cred = await ctx.post('credentials', {
      name: 'fixture',
      type: 'SSH_PASSWORD',
      secret: { password: secret },
    });
    const targets = [];
    for (const { username, port, host, name, host_key_fingerprint } of servers) {
      const { id } = await ctx.post('servers', {
        username,
        port,
        host,
        name,
        credentialId: cred.id,
        hostKeyFingerprint: host_key_fingerprint,
      });
      targets.push({ id, username });
    }
    await measure('go', { ...ctx, servers: targets });
  });
  const tsWorker = app.get(TaskWorkerService);
  try {
    tsWorker.start();
    await measure('ts', { db, servers, cookie, origin: await app.getUrl() });
  } finally {
    await tsWorker.shutdown();
  }
  const comparison = [1, 10, 50].map((count) => {
    const median = (owner, metric) =>
      percentile(rounds.filter((r) => r.count === count && r.owner === owner).map(metric), 0.5);
    const p95 = (r) => r.targetLatencyMs.p95;
    const goMs = median('go', p95),
      tsMs = median('ts', p95);
    const queue = (r) => r.queueMs;
    const execution = (r) => r.claimedToTargetP95Ms;
    return {
      count,
      goMs,
      tsMs,
      needsReview: goMs > tsMs * 1.1,
      queueMs: { go: median('go', queue), ts: median('ts', queue) },
      claimedToTargetP95Ms: { go: median('go', execution), ts: median('ts', execution) },
    };
  });
  const report = {
    revision: execFileSync('git', ['rev-parse', 'HEAD'], { encoding: 'utf8' }).trim(),
    binarySha256: createHash('sha256')
      .update(await readFile(process.env.VEYOPS_BINARY))
      .digest('hex'),
    driver,
    node: process.version,
    platform: os.platform(),
    arch: os.arch(),
    cpu: os.cpus()[0]?.model,
    sshFixture: 'loopback',
    maxParallel: 10,
    order: ['go', 'ts'],
    rounds,
    comparison,
  };
  await mkdir(dirname(output), { recursive: true });
  await writeFile(output, JSON.stringify(report, null, 2) + '\n');
  console.log(driver, 'host workload', JSON.stringify(comparison));
}
module.exports = { measureHostLoad };
