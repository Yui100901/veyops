const assert = require('node:assert/strict');
const { randomUUID, createHash } = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { mkdir, writeFile, appendFile, readFile } = require('node:fs/promises');
const { cpus, platform, arch } = require('node:os');
const { sql } = require('kysely');
const { resolve, join, dirname } = require('node:path');

const initial = '就绪\n';
const addition = '2026-01-01T00:00:00Z fixture 中文日志\n'.repeat(128);
const expected = initial + addition;

async function subscribe(url, cookie, signal, onReady, traceId) {
  const response = await fetch(url, { headers: { cookie, 'X-Request-ID': traceId }, signal });
  assert.equal(response.status, 200);
  assert.match(response.headers.get('content-type') || '', /text\/event-stream/);
  const decoder = new TextDecoder('utf-8', { fatal: true });
  let pending = '',
    received = '',
    deliveredAt,
    ready = false,
    terminal = false;
  for await (const chunk of response.body) {
    pending += decoder.decode(chunk, { stream: true });
    let delimiter;
    while ((delimiter = /\r?\n\r?\n/.exec(pending))) {
      const lines = pending.slice(0, delimiter.index).split(/\r?\n/);
      pending = pending.slice(delimiter.index + delimiter[0].length);
      const data = lines.find((line) => line.startsWith('data:'));
      if (!data) continue;
      assert.ok(!terminal, 'unexpected event after completion');
      const event = JSON.parse(data.slice(5));
      received += event.content;
      assert.equal(event.nextOffset, Buffer.byteLength(received));
      assert.ok(expected.startsWith(received), 'lost or duplicated log bytes');
      if (!ready && received === initial) {
        ready = true;
        onReady();
      }
      if (deliveredAt === undefined && received === expected) deliveredAt = performance.now();
      if (event.complete) {
        assert.equal(event.status, 'SUCCESS');
        assert.equal(received, expected);
        terminal = true;
      }
    }
  }
  assert.ok(terminal && deliveredAt !== undefined, 'log stream ended before terminal receipt');
  return deliveredAt;
}

function percentile(values, p) {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.ceil(sorted.length * p) - 1];
}
const round = (value) => Number(value.toFixed(3));

async function sample({ db, userId, data, origin, cookie, count }) {
  const taskId = randomUUID(),
    traceId = randomUUID();
  const key = 'logs/' + taskId + '.log',
    file = join(data, key);
  const now = Date.now();
  await writeFile(file, initial);
  await db
    .insertInto('tasks')
    .values({
      id: taskId,
      name: 'Log subscriber benchmark',
      task_type: 'COMMAND',
      status: 'RUNNING',
      created_by: userId,
      payload_json: JSON.stringify({
        targets: [],
        steps: [],
        strategy: 'PARALLEL',
        maxParallel: 1,
        failurePolicy: 'CONTINUE',
        timeout: 300,
      }),
      created_at: now,
      updated_at: now,
      lease_owner: 'benchmark',
      lease_expires_at: now + 120000,
      log_file_key: key,
    })
    .execute();
  const url = origin + '/api/v1/tasks/' + taskId + '/logs/stream';
  const connected = Promise.withResolvers();
  const cancel = new AbortController();
  const signal = AbortSignal.any([cancel.signal, AbortSignal.timeout(30000)]);
  let active = 0;
  const streams = Promise.all(
    Array.from({ length: count }, (_, i) =>
      subscribe(
        url,
        cookie,
        signal,
        () => {
          if (++active === count) connected.resolve();
        },
        traceId + '-' + i,
      ),
    ),
  );
  try {
    await Promise.race([connected.promise, streams]);
    assert.equal(active, count, 'every subscriber must be connected before the write');
    const start = performance.now();
    await appendFile(file, addition);
    await db
      .updateTable('tasks')
      .set({
        status: 'SUCCESS',
        finished_at: Date.now(),
        lease_owner: null,
        lease_expires_at: null,
      })
      .where('id', '=', taskId)
      .execute();
    const arrivals = (await streams).map((time) => time - start);
    return {
      traceId,
      taskId,
      subscribers: count,
      payloadBytes: Buffer.byteLength(addition),
      p50Ms: round(percentile(arrivals, 0.5)),
      p95Ms: round(percentile(arrivals, 0.95)),
      p99Ms: round(percentile(arrivals, 0.99)),
      deliveredBytesPerSecond: round(
        (count * Buffer.byteLength(addition) * 1000) / Math.max(...arrivals),
      ),
      allCompletedMs: round(performance.now() - start),
    };
  } catch (cause) {
    throw new Error(
      `log subscriber trial at ${origin}, task ${taskId}: ${active}/${count} connected`,
      { cause },
    );
  } finally {
    cancel.abort();
    await streams.catch(() => {});
  }
}

async function measureLogSubscribers({ db, data, origin, cookie, driver, output }) {
  const { withLoadHost } = require('./load-fixture.cjs');
  await withLoadHost(driver, async (go) => {
    await compare({ ts: { db, data, origin, cookie }, go }, driver, output);
  });
}
async function compare(hosts, driver, output) {
  const db = hosts.ts.db;
  assert.ok(output, 'supply a JSON output path');
  for (const host of Object.values(hosts)) {
    host.userId = (
      await host.db
        .selectFrom('users')
        .select('id')
        .where('username', '=', 'root')
        .executeTakeFirstOrThrow()
    ).id;
    await mkdir(join(host.data, 'logs'), { recursive: true });
  }
  const version =
    driver === 'postgres'
      ? sql`select version() as version`
      : sql`select sqlite_version() as version`;
  const report = {
    databaseVersion: (await version.execute(db)).rows[0].version,
    sha: execFileSync('git', ['rev-parse', 'HEAD'], { cwd: __dirname, encoding: 'utf8' }).trim(),
    goBinarySha256: createHash('sha256')
      .update(await readFile(process.env.VEYOPS_BINARY))
      .digest('hex'),
    database: driver,
    node: process.version,
    platform: platform(),
    arch: arch(),
    cpu: cpus()[0].model,
    measured: 'append to receipt by already-connected subscribers',
    trials: [],
    comparisons: [],
  };
  for (const owner of ['ts', 'go']) await sample({ ...hosts[owner], count: 1 });
  for (const count of [1, 20, 100]) {
    for (let repeat = 1; repeat <= 3; repeat++) {
      for (const owner of repeat % 2 ? ['ts', 'go'] : ['go', 'ts']) {
        const result = await sample({ ...hosts[owner], count });
        report.trials.push({ owner, repeat, ...result });
      }
    }
    const medians = Object.fromEntries(
      ['go', 'ts'].map((owner) => [
        owner,
        percentile(
          report.trials
            .filter((t) => t.owner === owner && t.subscribers === count)
            .map((t) => t.p95Ms),
          0.5,
        ),
      ]),
    );
    const ratio = medians.go / medians.ts;
    report.comparisons.push({
      subscribers: count,
      medianTrialP95Ms: medians,
      goToTsRatio: round(ratio),
      needsReview: ratio > 1.1,
    });
  }
  const path = resolve(output);
  await mkdir(dirname(path), { recursive: true });
  await writeFile(path, JSON.stringify(report, null, 2) + '\n');
  console.log(driver, JSON.stringify(report.comparisons), path);
}
module.exports = { measureLogSubscribers };
