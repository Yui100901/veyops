const assert = require('node:assert/strict');

const { setTimeout: delay } = require('node:timers/promises');
const { fixture, eventually } = require('./fixture.cjs');
const { lab } = require('./mqtt-fixture.cjs');
const { defineLights, connectLight, dim, feedback, sample } = require('./lighting.cjs');

const preflight = ({ call }, module, action) =>
  call('POST', 'modules/preflight', { module, action }, 200);
const applyBody = (p, timeoutSeconds = 20) => ({
  module: p.module,
  action: p.action,
  expectedRevision: p.revision,
  affected: p.affected,
  token: p.token,
  reason: '机房检修',
  timeoutSeconds,
});
async function change(ctx, module, action, phase) {
  const p = await preflight(ctx, module, action);
  const r = await ctx.call('POST', 'modules/apply', applyBody(p), 200);
  const end = await eventually(async () => {
    const { current } = await ctx.get('modules/manage');
    return !['DRAINING', 'ENABLING'].includes(current.phase) && current;
  }, 35000);
  assert.equal(end.revision, r.revision);
  assert.equal(end.phase, phase, end.problem);
  return end;
}
const online = async (ctx) =>
  eventually(async () => (await ctx.get('node-mqtt'))[0].health.state === 'ONLINE', 18000);
async function setup(ctx, secret, config) {
  const [a, b] = await defineLights(ctx);
  const key = await ctx.post('credentials', {
    name: '现场连接',
    type: 'API_KEY',
    secret: { apiKey: secret },
  });
  const endpoint = await ctx.post('node-mqtt', { name: '北区接入', config, credentialId: key.id });
  for (const d of [a, b]) await connectLight(ctx, d, endpoint.id);
  await online(ctx);
  return { a, b, key, endpoint };
}
async function crash(driver) {
  await fixture(driver, async ({ root, serve, sql, cli }) =>
    lab(root, {}, async ({ broker, open, trust, secret, config, start }) => {
      let a, b, key, first, second, accepted, dispatched, pending;
      const opts = { ...trust, GO_WORKER_MAX_JOBS: '2' };
      const duration = driver === 'sqlite' ? 59 : 12;
      await serve(
        opts,
        async (ctx) => {
          cli(
            ['serve', '--standalone'],
            { ...opts, PORT: new URL(ctx.origin).port },
            /another (SQLite worker|standalone host)/,
          );
          ({ a, b, key } = await setup(ctx, secret, config));
          first = await open(a.externalId);
          second = await open(b.externalId);
          assert.ok(await first.publish(sample('initial', 22.3)));
          await eventually(
            async () => (await ctx.get('nodes/' + a.id + '/reports')).items.length === 1,
          );
          accepted = await dim(ctx, a, 60, 120);
          assert.equal((await first.command()).command.operationId, accepted.op);
          assert.ok(await first.publish(feedback(accepted.op, 'ACCEPTED')));
          await accepted.wait((t) => t.status === 'ACCEPTED');
          dispatched = await dim(ctx, b, 70, 120);
          assert.equal((await second.command()).command.operationId, dispatched.op);
          await dispatched.wait((t) => t.transportAckedAt);
          pending = await dim(ctx, a, 99, 120);
          assert.equal((await pending.get()).status, 'PENDING');
          const p = await preflight(ctx, 'mqtt', 'DISABLE');
          assert.equal(p.waiting, 2);
          assert.equal(p.counts.TASK, 3);
          assert.equal(p.counts.NODE, 2);
          assert.equal(p.counts.CONNECTION, 1);
          assert.ok(!JSON.stringify(p).includes(secret));
          await ctx.call('POST', 'modules/apply', { ...applyBody(p), affected: [] }, 409);
          const concurrent = () =>
            fetch(ctx.origin + '/api/v1/modules/apply', {
              method: 'POST',
              headers: { cookie: ctx.cookie, 'content-type': 'application/json' },
              body: JSON.stringify(applyBody(p, duration)),
            });
          const responses = await Promise.all([concurrent(), concurrent()]);
          assert.deepEqual(responses.map((r) => r.status).sort(), [200, 409]);
          for (const r of responses) await r.json();
          const m = await ctx.get('modules/manage');
          assert.equal(m.current.phase, 'DRAINING');
          assert.equal(m.progress.waiting, 2);
          assert.equal(m.history.length, 1);
          assert.equal((await pending.get()).status, 'CANCELLED');
          await ctx.call(
            'POST',
            'node-actions/preview',
            {
              target: { nodeId: a.id },
              capability: { key: 'light.dim', version: 1 },
              parameters: { level: 50 },
            },
            409,
          );
          assert.ok(await first.publish(sample('no-telemetry', 26.7)));
          await delay(350);
          assert.equal((await ctx.get('nodes/' + a.id + '/reports')).items.length, 1);
          console.log(
            'PASS',
            driver,
            'unsent cancelled, accepted + unacknowledged held, single revision, new actions and reports blocked',
          );
        },
        undefined,
        undefined,
        { crashAfterVerify: true },
      );
      // Respect the real SQLite owner lease. Never clear a live lease to
      // manufacture an early takeover.
      if (driver === 'sqlite') await delay(46000);
      cli('check-standalone', opts);
      await serve(opts, async (ctx) => {
        const task = (work) => ctx.get('tasks/' + work.taskId);
        const resumed = await ctx.get('modules/manage');
        assert.equal(resumed.current.phase, 'DRAINING');
        assert.equal(resumed.progress.waiting, 2);
        const reply = feedback(accepted.op);
        await eventually(async () => {
          assert.ok(await first.publish(reply));
          return (await task(accepted)).status === 'SUCCESS';
        }, 7000);
        assert.equal((await task(accepted)).nodeTargets[0].receipts.length, 1);
        await ctx.call('PATCH', 'credentials/' + key.id, { status: 'DISABLED' });
        assert.ok(await second.publish(feedback(dispatched.op)));
        const final = await eventually(async () => {
          const m = await ctx.get('modules/manage');
          return m.current.phase === 'DISABLED' && m;
        }, 25000);
        assert.equal(final.progress.needsAttention, 1);
        assert.equal(final.progress.waiting, 0);
        assert.equal((await task(dispatched)).status, 'NEEDS_ATTENTION');
        assert.equal((await task(dispatched)).nodeTargets[0].receipts.length, 0);
        assert.equal((await task(pending)).status, 'CANCELLED');
        assert.equal(first.inbox.length + second.inbox.length, 0);
        assert.deepEqual(
          (
            await sql(
              "select attempt_count as n from tasks where task_type='NODE_ACTION' order by attempt_count",
            )
          ).map((r) => Number(r.n)),
          [0, 1, 1],
        );
        console.log(
          'PASS',
          driver,
          'SIGKILL recovery, original receipt accepted, revoked receipt denied, deadline uncertain, no redelivery',
        );
        await ctx.call('PATCH', 'credentials/' + key.id, { status: 'ACTIVE' });
        await first.close();
        await second.close();
        await broker.close();
        const failed = await change(ctx, 'mqtt', 'ENABLE', 'FAILED');
        assert.match(failed.problem, /MQTT/);
        const caps = await ctx.get('modules');
        assert.ok(caps.enabled.includes('monitor') && !caps.enabled.includes('mqtt'));
        assert.equal((await ctx.get('nodes/' + a.id + '/reports')).items.length, 1);
        const restarted = await start();
        await change(ctx, 'mqtt', 'ENABLE', 'ENABLED');
        await online(ctx);
        const device = await open(a.externalId);
        assert.ok(await device.publish(sample('after-enable', 23.9)));
        await eventually(
          async () => (await ctx.get('nodes/' + a.id + '/reports')).items.length === 2,
        );
        const work = await dim(ctx, a, 88);
        const packet = await device.command();
        assert.equal(packet.command.operationId, work.op);
        assert.ok(await device.publish(feedback(work.op)));
        await work.wait((_, t) => t.status === 'SUCCESS');
        await delay(300);
        assert.equal(device.inbox.length, 0);
        const enabled = await ctx.get('modules');
        for (const k of ['subscriptions', 'timers', 'taskTypes'])
          assert.equal(new Set(enabled[k]).size, enabled[k].length);
        assert.equal((await ctx.get('node-mqtt'))[0].health.received, 2);
        assert.ok(!JSON.stringify(await ctx.get('modules/manage')).includes(secret));
        await device.close();
        await restarted.close();
        console.log(
          'PASS',
          driver,
          'failed enable isolated, historical readings retained, fresh subscription and exactly one new command',
        );
      });
    }),
  );
}
if (require.main === module)
  Promise.all(
    (process.argv.length > 2 ? process.argv.slice(2) : ['sqlite', 'postgres']).map(crash),
  ).catch((e) => {
    console.error(e);
    process.exitCode = 1;
  });
module.exports = { preflight, applyBody, change, online, setup, crash };
