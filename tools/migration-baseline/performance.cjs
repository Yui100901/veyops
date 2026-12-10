const assert = require('node:assert/strict');
const os = require('node:os');
const { sql } = require('kysely');
const { writeFile } = require('node:fs/promises');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const { TasksService } = require('../../apps/api/dist/modules/tasks/tasks.service');
const { TaskWorkerService } = require('../../apps/api/dist/modules/tasks/task-worker.service');
const { TaskHandlerRegistry } = require('../../apps/api/dist/modules/tasks/task-handler.registry');
const percentile = (items, p) => [...items].sort((a, b) => a - b)[Math.ceil(items.length * p) - 1];
module.exports = async function measure({ app, db, request, user, out }) {
  const server = app.getHttpServer();
  const connected = () =>
    new Promise((resolve, reject) => server.getConnections((e, n) => (e ? reject(e) : resolve(n))));
  const samples = [];
  const concurrency = 4,
    perClient = 25;
  let peakConnections = 0,
    peakRss = process.memoryUsage().rss;
  await request('/project-catalog');
  const start = performance.now();
  await Promise.all(
    Array.from({ length: concurrency }, async () => {
      for (let i = 0; i < perClient; i++) {
        const t = performance.now();
        const result = await request('/project-catalog');
        assert.equal(result.data.projects.length, 1);
        samples.push(performance.now() - t);
        peakConnections = Math.max(peakConnections, await connected());
        peakRss = Math.max(peakRss, process.memoryUsage().rss);
      }
    }),
  );
  const elapsed = performance.now() - start;
  const dbConnections =
    process.env.DATABASE_CLIENT === 'postgres'
      ? Number(
          (
            await sql`select count(*) as count from pg_stat_activity where datname=current_database()
        and application_name=current_setting('application_name')`.execute(db)
          ).rows[0].count,
        )
      : 1;

  // Exercise the real queue, claim, SQL and finalizer while excluding SSH latency.
  app.get(TaskHandlerRegistry).register({
    type: 'BASELINE_LOCAL',
    async execute(task, ctx) {
      const target = await ctx.startTarget(task.payload.targets[0].id);
      await ctx.finishTarget(target, 'SUCCESS', 0);
    },
  });
  const tasks = app.get(TasksService);
  const ids = [];
  for (let i = 0; i < 6; i++)
    ids.push(
      (
        await tasks.create(
          {
            type: 'BASELINE_LOCAL',
            name: 'Queue sample',
            payload: {
              targets: [
                {
                  id: '10000000-0000-4000-8000-000000000001',
                  name: 'Fixture host',
                  host: '127.0.0.1',
                  port: 22,
                  username: 'fixture',
                },
              ],
              steps: [],
              strategy: 'PARALLEL',
              maxParallel: 1,
              failurePolicy: 'CONTINUE',
              timeout: 5,
            },
          },
          user,
        )
      ).id,
    );
  app.get(TaskWorkerService).start();
  const deadline = Date.now() + 30000;
  let results;
  do {
    results = await Promise.all(ids.map((id) => tasks.get(id)));
    if (results.every((r) => r.status === 'SUCCESS')) break;
    assert.ok(
      Date.now() < deadline,
      'worker failed to complete local tasks: ' + results.map((r) => r.status),
    );
    await delay(100);
  } while (true);
  const waits = results.map((r) => r.startedAt - r.createdAt);
  await writeFile(
    join(out, 'performance.json'),
    JSON.stringify(
      {
        tag: 'pre-go-20261209',
        database: process.env.DATABASE_CLIENT,
        node: process.version,
        os: os.platform(),
        arch: os.arch(),
        cpu: os.cpus()[0]?.model,
        availableParallelism: os.availableParallelism(),
        hostMemoryBytes: os.totalmem(),
        workload: {
          route: 'GET /api/v1/project-catalog',
          projects: 1,
          concurrency,
          requests: samples.length,
          queueJobs: waits.length,
        },
        requestsPerSecond: +((samples.length * 1000) / elapsed).toFixed(2),
        p95Ms: +percentile(samples, 0.95).toFixed(2),
        sampledPeakRssBytes: peakRss,
        peakHttpConnections: peakConnections,
        dbConnectionsAfterHttp: dbConnections,
        queueWaitMs: waits,
        queueP95Ms: percentile(waits, 0.95),
      },
      null,
      2,
    ) + '\n',
  );
};
