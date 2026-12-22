const { join, dirname } = require('node:path');
const { execFileSync, spawn } = require('node:child_process');
const net = require('node:net');
const { once } = require('node:events');
const { randomBytes } = require('node:crypto');
const { createInterface } = require('node:readline');
const assert = require('node:assert/strict');
const { change, preflight, applyBody } = require('./module-lifecycle.cjs');
const { fixture, eventually } = require('./fixture.cjs');
const { withPeer } = require('../node-management/gateway-fixture.cjs');
const { defineLights, connectLight, feedback, dim } = require('./lighting.cjs');

async function run(driver) {
  await fixture(driver, async ({ root, serve, bin, sql }) =>
    withPeer(async (_, trust) => {
      const timer = net.createServer().listen(0, '127.0.0.1');
      await once(timer, 'listening');
      const address = '127.0.0.1:' + timer.address().port;
      await new Promise((resolve) => timer.close(resolve));
      const env = {
        ...trust,
        VEYOPS_WSS_ADDR: address,
        VEYOPS_WSS_CERT: trust.SSL_CERT_FILE,
        VEYOPS_WSS_KEY: join(dirname(trust.SSL_CERT_FILE), 'key.pem'),
        VEYOPS_MODULES: 'core,access,resources,nodes,credentials,actions,telemetry,wss',
      };
      const client = process.env.WSS_CLIENT || join(root, 'client');
      if (!process.env.WSS_CLIENT)
        execFileSync('go', ['build', '-o', client, './tools/platform/wssclient']);
      const keys = [randomBytes(24).toString('hex'), randomBytes(24).toString('hex')];
      const logs = [];
      const capture = (b) => logs.push(b.toString());
      let devices, pending;
      const children = [];
      const start = async (i, manual = true) => {
        const d = devices[i];
        const child = spawn(client, [], {
          env: {
            ...process.env,
            ...trust,
            VEYOPS_DEVICE_HOST: 'peer.invalid',
            VEYOPS_DEVICE_URL: 'wss://' + address + d.connectPath,
            VEYOPS_DEVICE_EXTERNAL_ID: d.externalId,
            VEYOPS_DEVICE_TOKEN: keys[i],
            VEYOPS_DEVICE_MANUAL: manual ? '1' : '0',
          },
        });
        children.push(child);
        const messages = [];
        child.stderr.on('data', capture);
        createInterface({ input: child.stdout }).on('line', (s) => messages.push(JSON.parse(s)));
        const read = (type) =>
          eventually(() => {
            const n = messages.findIndex((m) => m.type === type);
            if (n !== -1) return messages.splice(n, 1)[0];
            if (child.exitCode != null) throw Error('device exited while waiting for ' + type);
          });
        const welcome = await read('WELCOME');
        return {
          child,
          messages,
          welcome,
          read,
          send: (m) => child.stdin.write(JSON.stringify(m) + '\n'),
        };
      };
      try {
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
        for (const k of keys) assert.ok(!logs.join('').includes(k));
        console.log(
          'PASS',
          driver,
          'outbound WSS client, native reports and progress, standalone restart, reconciliation without replay and log redaction',
        );
      } finally {
        for (const child of children) if (child.exitCode == null) child.kill();
      }
    }),
  );
}
async function main() {
  for (const d of ['postgres', 'sqlite']) await run(d);
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
