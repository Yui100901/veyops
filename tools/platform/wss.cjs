const { withClients } = require('./wss-fixture.cjs');
const net = require('node:net');
const { once } = require('node:events');
const { randomBytes } = require('node:crypto');
const assert = require('node:assert/strict');
const { change, preflight, applyBody } = require('./module-lifecycle.cjs');
const { fixture, eventually } = require('./fixture.cjs');
const { withPeer } = require('../node-management/gateway-fixture.cjs');
const { defineLights, connectLight, feedback, dim } = require('./lighting.cjs');

async function run(driver) {
  await fixture(driver, async ({ root, serve, bin, sql }) =>
    withPeer(async (_, trust) =>
      withClients(root, trust, async ({ env, connect, capture, address }) => {
        env.VEYOPS_MODULES = 'core,access,resources,nodes,credentials,actions,telemetry,wss';
        let devices, pending;
        const start = (i, manual = true) => connect(devices[i], keys[i], manual);
        const keys = [randomBytes(24).toString('hex'), randomBytes(24).toString('hex')];
        await serve(
          env,
          async (ctx) => {
            devices = await defineLights(ctx);
            for (const [i, node] of devices.entries()) {
              const key = await ctx.post('credentials', {
                type: 'API_KEY',
                name: 'Client ' + i,
                secret: { apiKey: keys[i] },
              });
              const ep = await ctx.post('node-wss', {
                name: node.name,
                credentialId: key.id,
                config: {
                  externalId: node.externalId,
                  purposes: ['REPORT', 'RECEIPT', 'DISPATCH'],
                },
              });
              node.connectPath = ep.connectPath;
              await connectLight(ctx, node, ep.id);
              assert.equal((await fetch(ctx.origin + ep.connectPath)).status, 401);
              const plain = await fetch(ctx.origin + ep.connectPath, {
                headers: { authorization: 'Bearer invalid' },
              });
              assert.equal(plain.status, 426);
            }
            const automated = await start(1, false);
            const active = await start(0);
            await eventually(
              async () => (await ctx.get('nodes/' + devices[1].id + '/reports')).items.length === 1,
            );
            const run = await dim(ctx, devices[1]);
            await run.wait((x, t) => t.status === 'SUCCESS' && x.progress === 50);
            assert.equal(automated.child.exitCode, null);
            pending = await dim(ctx, devices[0], 50, 18);
            const cmd = await active.read('COMMAND');
            assert.equal(cmd.operationId, pending.op);
            active.send(feedback(cmd.operationId, 'ACCEPTED'));
            await active.read('ACK');
            await pending.wait((x) => x.status === 'ACCEPTED');
          },
          bin,
          capture,
        );
        await serve(
          env,
          async (ctx) => {
            const current = await start(0);
            assert.equal(current.welcome.pending[0].operationId, pending.op);
            await eventually(
              async () => (await ctx.get('tasks/' + pending.taskId)).status === 'NEEDS_ATTENTION',
              30000,
            );
            current.send(feedback(pending.op));
            assert.equal((await current.read('ACK')).disposition, 'LATE');
            current.send({ type: 'HEARTBEAT' });
            await current.read('PONG');
            assert.equal(current.messages.length, 0);
            assert.equal((await ctx.get('tasks/' + pending.taskId)).status, 'NEEDS_ATTENTION');
            const count = await sql(
              'select count(*) as n from node_action_targets where node_id=?',
              devices[0].id,
            );
            assert.equal(Number(count[0].n), 1);
            if (driver === 'sqlite') {
              await eventually(() => current.child.exitCode !== null, 35000);
              assert.equal(current.messages.length, 0);
              console.log('PASS missed heartbeat disconnected an idle peer');
            }
            const one = await start(1);
            const work = await dim(ctx, devices[1], 70, 30);
            assert.equal((await one.read('COMMAND')).operationId, work.op);
            const plan = await preflight(ctx, 'wss', 'DISABLE');
            assert.equal(plan.waiting, 1);
            await ctx.call('POST', 'modules/apply', applyBody(plan), 200);
            one.send(feedback(work.op));
            await work.wait((_, t) => t.status === 'SUCCESS');
            await eventually(
              async () => (await ctx.get('modules/manage')).current.phase === 'DISABLED',
            );
            await eventually(() => one.child.exitCode !== null);
            // Occupy the same address to prove shutdown released the socket
            // and a failed rebind does not terminate the management host.
            const occupied = net.createServer().listen(Number(address.split(':')[1]), '127.0.0.1');
            await once(occupied, 'listening');
            try {
              const failure = await change(ctx, 'wss', 'ENABLE', 'FAILED');
              assert.match(failure.problem, /WSS/);
              assert.ok((await ctx.get('modules')).enabled.includes('telemetry'));
            } finally {
              await new Promise((resolve) => occupied.close(resolve));
            }
            await change(ctx, 'wss', 'ENABLE', 'ENABLED');
            const fresh = await start(1);
            assert.notEqual(fresh.welcome.generation, one.welcome.generation);
            const after = await dim(ctx, devices[1]);
            assert.equal((await fresh.read('COMMAND')).operationId, after.op);
            fresh.send(feedback(after.op));
            await after.wait((_, t) => t.status === 'SUCCESS');
            assert.ok(!fresh.messages.some((m) => m.type === 'COMMAND'));
            console.log(
              'PASS',
              driver,
              'WSS drain, port release, failed rebind isolation and one fresh listener',
            );
          },
          bin,
          capture,
        );
      }),
    ),
  );
  console.log(
    'PASS',
    driver,
    'outbound WSS client, native reports and progress, standalone restart, reconciliation without replay and log redaction',
  );
}
async function main() {
  for (const d of ['postgres', 'sqlite']) await run(d);
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
