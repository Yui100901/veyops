// After npm run compat:build with NODE_PATH=apps/api/node_modules, run node --test tools/acceptance/target-batch-preview.cjs.
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { performance } = require('node:perf_hooks');
const { setTimeout: delay } = require('node:timers/promises');
const {
  GraphRunnerService,
} = require('../../apps/api/dist/modules/execution-graphs/graph-runner.service');

const ids = (n) => Array.from({ length: n }, (_, i) => 'host-' + String(i).padStart(3, '0'));

function fixture(serverIds, check, progress) {
  const runner = Object.create(GraphRunnerService.prototype);
  let active = 0;
  let peak = 0;
  runner.prepare = async (_projectId, _flowId, _request, { batchServerId }) => {
    peak = Math.max(peak, ++active);
    try {
      await check(batchServerId);
      return { preview: { configurationHash: batchServerId }, simplified: { sources: [] } };
    } finally {
      active--;
    }
  };
  const result = runner.prepareTargetBatch(
    'project',
    'flow',
    { version: 1 },
    serverIds,
    { definitionOverride: { graphId: 'graph', definition: {} } },
    progress,
  );
  return { result, peak: () => peak };
}

test('batch preview measures 1, 10 and 50 twenty-millisecond target checks with a ceiling of four', async (t) => {
  for (const size of [1, 10, 50]) {
    const durations = [];
    for (let i = 0; i < 3; i++) {
      const targets = ids(size);
      const start = performance.now();
      const run = fixture(targets, () => delay(20));
      const { prepared } = await run.result;
      durations.push(Math.round(performance.now() - start));
      assert.equal(run.peak(), Math.min(4, size));
      assert.deepEqual(
        prepared.map(({ serverId }) => serverId),
        targets,
      );
    }
    durations.sort((a, b) => a - b);
    t.diagnostic(
      JSON.stringify({
        targets: size,
        delayMs: 20,
        peak: Math.min(4, size),
        medianMs: durations[1],
        samplesMs: durations,
      }),
    );
  }
});

test('one slow target does not block new checks or change result order and hash', async () => {
  const targets = ids(10);
  const held = Promise.withResolvers();
  const restFinished = Promise.withResolvers();
  const completed = [];
  const run = fixture(targets, async (id) => {
    if (id === targets[0]) await held.promise;
    completed.push(id);
    if (completed.length === targets.length - 1) restFinished.resolve();
  });
  // Release on timeout too, so a regression to a serial loop ends with an assertion.
  const deadline = setTimeout(
    () => restFinished.reject(Error('waiting behind the first target')),
    3000,
  );
  try {
    await restFinished.promise;
    assert.ok(!completed.includes(targets[0]));
  } finally {
    clearTimeout(deadline);
    held.resolve();
  }
  const delayed = await run.result;
  const undelayed = await fixture(targets, () => Promise.resolve()).result;
  assert.deepEqual(delayed, undelayed);
  assert.deepEqual(
    delayed.prepared.map(({ serverId }) => serverId),
    targets,
  );
});
