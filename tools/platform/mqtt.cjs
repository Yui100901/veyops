const assert = require('node:assert/strict');
const { setTimeout: delay } = require('node:timers/promises');
const { fixture, eventually } = require('./fixture.cjs');
const { defineLights, connectLight, sample, feedback, dim } = require('./lighting.cjs');
const { lab } = require('./mqtt-fixture.cjs');
async function mqtt(driver, custom) {
  await fixture(driver, async ({ root, serve, sql }) =>
    lab(root, custom, async ({ broker, start, open, topic, trust, secret, config }) => {
      await serve(
        {
          ...trust,
          VEYOPS_MODULES: 'core,access,resources,credentials,nodes,telemetry,actions,mqtt',
        },
        async (ctx) => {
          const { get, call, post } = ctx;
          const [a, b] = await defineLights(ctx);
          const key = await post('credentials', {
            name: 'Broker secret',
            type: 'API_KEY',
            secret: { apiKey: secret },
          });
          const params = { name: '工厂', config, credentialId: key.id };
          for (const patch of [
            { origin: 'mqtt://peer.invalid:1883' },
            { address: '127.0.0.1' },
            { transport: 'WSS', path: '/mqtt?token=bad' },
            { path: '/../test' },
            { transport: 'H2' },
            { prefix: 'foo/+' },
            { topics: { REPORT: 'receipt' } },
            { origin: 'mqtts://user:secret@peer.invalid:443' },
          ]) {
            await call('POST', 'node-mqtt', { ...params, config: { ...config, ...patch } }, 400);
          }
          const socket = config.transport === 'WSS';
          let ep = await post(
            'node-mqtt',
            socket
              ? {
                  ...params,
                  config: {
                    ...config,
                    transport: 'TLS',
                    origin: config.origin.replace('wss:', 'mqtts:'),
                    path: '',
                  },
                }
              : params,
          );
          for (const device of [a, b]) await connectLight(ctx, device, ep.id);
          if (socket) {
            const update = async (patch) => {
              ep = await call('PATCH', 'node-mqtt/' + ep.id, {
                config: { ...config, ...patch },
                expectedRevision: ep.revision,
              });
            };
            for (const [patch, diagnosis] of [
              [{ path: '/wrong' }, /路径/],
              [{ origin: config.origin.replace('peer.invalid', 'mismatch.invalid') }, /证书/],
            ]) {
              await update(patch);
              const failure = await call(
                'POST',
                'node-mqtt/' + ep.id + '/test',
                { expectedRevision: ep.revision },
                502,
              );
              assert.match(failure.message, diagnosis);
            }
            await update({});
            assert.equal(
              (await get('nodes/' + a.id + '/routes')).items[0].routes[0].endpointId,
              ep.id,
            );
            console.log(
              'PASS',
              driver,
              'MQTT over WSS, original capability bindings, path and certificate diagnostics',
            );
          }
          const list = () => get('node-mqtt');
          const health = async () => (await list())[0].health;
          const online = () => eventually(async () => (await health()).state === 'ONLINE', 18000);
          const verify = await call(
            'POST',
            'node-mqtt/' + ep.id + '/test',
            { expectedRevision: ep.revision },
            200,
          );
          assert.equal(verify.connected, true);
          assert.ok(!JSON.stringify(await list()).includes(secret));
          await call('POST', 'node-mqtt', { ...params, name: '重复' }, 409);
          await online();
          const first = await open(a.externalId),
            second = await open(b.externalId);
          const history = async (node) => (await get('nodes/' + node.id + '/reports')).items;
          const initial = sample('first', 21.6);
          assert.ok(await first.publish(initial));
          assert.ok(await first.publish(initial));
          assert.ok(await second.publish(sample('first', 23.3)));
          await eventually(async () => (await history(b)).length === 1);
          assert.equal((await history(a))[0].data.temperature, 21.6);
          assert.equal((await history(a)).length, 1);
          console.log(
            'PASS',
            driver,
            'TLS, ACL subscription, native reporting and duplicate suppression',
          );
          const work = await dim(ctx, a);
          const received = await first.command();
          assert.equal(received.qos, 1);
          assert.equal(received.retained, false);
          assert.equal(received.command.operationId, work.op);
          assert.equal(received.outcome, 'APPLIED');
          assert.equal(received.command.parameters.level, 80);
          await work.wait((t) => t.transportAckedAt && t.status === 'DISPATCHING');
          const inject = (body) => broker.send({ topic: topic(a.externalId, 'COMMAND'), body });
          assert.ok(await inject(received.command));
          assert.equal((await first.command()).outcome, 'DUPLICATE');
          assert.ok(
            await inject({
              ...received.command,
              operationId: 'expired',
              deadlineAt: Date.now() - 1,
            }),
          );
          const expired = await first.command();
          assert.equal(expired.outcome, 'EXPIRED');
          assert.equal(expired.effects, 1);
          const result = feedback(work.op);
          assert.ok(await second.publish(result));
          await eventually(async () => (await health()).rejected >= 1);
          assert.equal((await work.get()).nodeTargets[0].status, 'DISPATCHING');
          assert.ok(await first.publish(result));
          assert.ok(await first.publish(result));
          await work.wait((_, task) => task.status === 'SUCCESS');
          assert.equal((await work.get()).nodeTargets[0].receipts.length, 1);
          assert.equal(
            await second.send({ op: 'subscribe', topic: topic(a.externalId, 'COMMAND') }),
            false,
          );
          assert.equal(await second.publish(sample('forged', 21), a.externalId), false);
          assert.equal((await history(a)).length, 1);
          assert.equal(second.inbox.length, 0);
          console.log(
            'PASS',
            driver,
            'QoS1, expiry, command deduplication, broker vs device acknowledgement, native receipts and cross-device denial',
          );
          const interrupt = await dim(ctx, a, 42, 3);
          await first.command();
          await interrupt.wait((t) => t.transportAckedAt);
          await broker.close();
          await eventually(async () => (await health()).state !== 'ONLINE');
          await first.close();
          await second.close();
          const restarted = await start();
          const sensor = await open(a.externalId);
          assert.ok(await sensor.publish(sample('retained', 24.1), a.externalId, true));
          await online();
          await interrupt.wait((_, t) => t.status === 'NEEDS_ATTENTION');
          await eventually(async () =>
            (await history(a)).some((r) => r.messageId === 'retained' && r.retained),
          );
          const before = (await health()).received;
          assert.ok(await sensor.publish(sample('offline', 21.7, { historical: true })));
          await eventually(async () => (await history(a)).some((r) => r.historical));
          await delay(250);
          assert.equal((await health()).received, before + 1);
          assert.equal(sensor.inbox.length, 0);
          await call('PATCH', 'credentials/' + key.id, { status: 'DISABLED' }, 200);
          assert.ok(await sensor.publish(sample('after-disable', 12)));
          await delay(300);
          assert.equal((await history(a)).length, 3);
          assert.equal((await health()).state, 'DISABLED');
          assert.equal(
            (
              await sql('select count(*) as n from node_message_records where retained=1')
            )[0].n.toString(),
            '1',
          );
          assert.ok(
            !JSON.stringify(await sql('select details_json from audit_logs')).includes(secret),
          );
          await sensor.close();
          await restarted.close();
          console.log(
            'PASS',
            driver,
            'restart, retained & historical flags, single subscription, no retry, credential revocation',
          );
        },
      );
    }),
  );
}
async function main() {
  const opts = process.argv.includes('--wss') ? { transport: 'WSS', path: '/service/mqtt' } : {};
  for (const d of ['sqlite', 'postgres'])
    await mqtt(
      d,
      d === 'sqlite'
        ? opts
        : {
            ...opts,
            prefix: 'floor/west',
            topics: { REPORT: 'thermal', COMMAND: 'dim', RECEIPT: 'done' },
          },
    );
}
if (require.main === module)
  main().catch((e) => {
    console.error(e);
    process.exitCode = 1;
  });
module.exports = { mqtt };
