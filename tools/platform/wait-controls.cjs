const assert = require('node:assert/strict');
const { fixture, eventually } = require('./fixture.cjs');
const { withNodeSession } = require('../node-management/host.cjs');
const { graph, publish } = require('./flow-fixture.cjs');
function controls() {
  const nodes = [],
    edges = [],
    endpoints = [];
  const add = (start, type, config, exits) => {
    const id = start + '-gate',
      end = start + '-end';
    nodes.push(
      [start, 'START', start, { start: { scheduling: { mode: 'PARALLEL', timeoutSeconds: 180 } } }],
      [id, 'FUNCTION', type, { operation: type, ...config }],
    );
    edges.push([start, id]);
    for (const exit of exits) {
      const log = start + '-' + exit;
      nodes.push([log, 'LOG', log, { message: exit }]);
      edges.push([id, log, 'CASE:' + exit], [log, end]);
    }
    nodes.push([end, 'END', end]);
    endpoints.push([start, end]);
  };
  const exit = ['CONFIRM', 'REJECT', 'TIMEOUT', 'CANCEL'];
  for (const [name, seconds] of [
    ['human', 90],
    ['expiring', 3],
  ])
    add(
      name,
      'CONFIRM',
      { confirmation: { role: 'ADMIN', prompt: '核实现场状态', timeoutSeconds: seconds } },
      exit,
    );
  add(
    'sample',
    'ITERATE',
    {
      iteration: {
        probe: { type: 'NUMBER_VALUE', stepVersion: 1 },
        maxAttempts: 3,
        items: [21, 33, 55],
        key: 'value',
        op: 'GT',
        value: '30',
        intervalSeconds: 4,
      },
    },
    ['MET', 'EXHAUSTED'],
  );
  const def = graph(nodes, edges, endpoints);
  def.canvas.nodes.forEach((n, i) => {
    n.position = { x: 40 + (i % 7) * 195, y: 40 + Math.floor(i / 7) * 175 };
  });
  return def;
}
async function test(driver) {
  await fixture(driver, async ({ serve, bin, env, sql }) => {
    let base, first, sample, timeout;
    const path = (id) => base + '/runs/' + id;
    const wait = async (get, id) =>
      eventually(async () => {
        const r = await get(path(id));
        return r.status === 'SUCCESS' && r;
      }, 15000);
    const gate = (run, id) => run.nodes.find((n) => n.nodeId === id + '-gate');
    await serve({}, async (ctx) => {
      const project = await ctx.post('projects', { name: '现场确认', slug: 'control' });
      base = 'projects/' + project.id + '/execution-graph';
      await publish(ctx, base, controls());
      async function start(name) {
        const result = await ctx.post(base + '/flows/' + name + '/run-defaults', {
          version: 1,
          idempotencyKey: name,
        });
        assert.equal(result.outcome, 'STARTED');
        const run = await ctx.get(path(result.runId));
        assert.equal(run.status, 'WAITING');
        return run;
      }
      first = await start('human');
      timeout = await start('expiring');
      sample = await start('sample');
      assert.equal(gate(sample, 'sample').output.attempts, 1);
    });
    await serve({}, async ({ get, call, post }) => {
      assert.equal(
        gate(await get(path(first.id)), 'human').output.scopeHash,
        gate(first, 'human').output.scopeHash,
      );
      const complete = await wait(get, sample.id);
      const note = gate(complete, 'sample').output;
      assert.equal(note.branchId, 'CASE:MET');
      assert.deepEqual(
        note.rounds.map((r) => r.value),
        [21, 33],
      );
      assert.equal(note.rounds[0].at, gate(sample, 'sample').output.rounds[0].at);
      const expired = await wait(get, timeout.id);
      assert.equal(gate(expired, 'expiring').output.decision, 'TIMEOUT');
      await call(
        'POST',
        path(timeout.id) + '/nodes/expiring-gate/confirm',
        {
          expectedScopeHash: gate(timeout, 'expiring').output.scopeHash,
          decision: 'CONFIRM',
          reason: 'late',
        },
        409,
      );
      if (driver === 'postgres') {
        const confirmed = await post(path(first.id) + '/nodes/human-gate/confirm', {
          expectedScopeHash: gate(first, 'human').output.scopeHash,
          decision: 'REJECT',
          reason: '现场未准备',
        });
        assert.equal(gate(confirmed, 'human').output.decision, 'REJECT');
      }
    });
    if (driver === 'sqlite')
      await withNodeSession(bin, env, async ({ page, get, fit, snap }) => {
        const url = '/#/' + base;
        await page.goto(url + '?pane=draft&node=sample-gate');
        await page.getByText('有界检查', { exact: true }).last().waitFor();
        await page.getByLabel('检查间隔（秒）').waitFor();
        await snap('iteration');
        await page.goto(url + '?pane=history&run=' + first.id);
        await page.getByText('人工确认 · 核实现场状态', { exact: true }).waitFor();
        await page.getByLabel('处理依据').fill('查验通过');
        const send = page.waitForResponse((r) => r.url().endsWith('/human-gate/confirm'));
        await page.getByRole('button', { name: '确认', exact: true }).click();
        assert.equal((await send).status(), 201);
        await page.getByText(/确认 · 查验通过/).waitFor();
        assert.equal(gate(await get(path(first.id)), 'human').output.branchId, 'CASE:CONFIRM');
        await fit();
        await snap('confirmed');
      });
    const results = await sql(
      "select resource_id from audit_logs where action='execution-flow.confirmation'",
    );
    assert.equal(results.length, 2);
    assert.equal((await sql('select id from tasks')).length, 0);
    console.log(
      driver,
      'real restarts, scoped human decision, timeout, second-round exit and no duplicate calls passed',
    );
  });
}
(async () => {
  for (const driver of ['sqlite', 'postgres']) await test(driver);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
