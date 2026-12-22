const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { withPeer } = require('../node-management/gateway-fixture.cjs');
const { powerRoom } = require('../node-management/action-fixture.cjs');
const { fixture, eventually } = require('./fixture.cjs');

async function upgrade(driver) {
  const base = process.env.VEYOPS_BASE_BINARY;
  assert.ok(base, 'Set VEYOPS_BASE_BINARY to the binary built from 90e8a404');
  await fixture(
    driver,
    async ({ serve, sql, cli }) =>
      withPeer(async (peer, tls) => {
        let room, server, task, failed;
        const fingerprint = 'a'.repeat(64);
        const action = { capability: { key: 'power.set', version: 1 }, parameters: { on: true } };
        await serve(
          tls,
          async (ctx) => {
            room = await powerRoom(ctx, peer);
            const credential = await ctx.post('credentials', {
              name: 'SSH',
              type: 'SSH_PASSWORD',
              secret: { password: randomUUID() },
            });
            server = await ctx.post('servers', {
              name: 'Host',
              host: '192.0.2.6',
              port: 22,
              username: 'deploy',
              credentialId: credential.id,
              hostKeyFingerprint: fingerprint,
              tags: ['test'],
            });
            action.target = { nodeId: room.a.id };
            const preview = await ctx.call('POST', 'node-actions/preview', action, 200);
            task = await ctx.post('node-actions/execute', {
              previewId: preview.previewId,
              confirmationId: randomUUID(),
            });
            await room.waitTask(task.taskId, (t) => t.nodeTargets[0].status === 'ACCEPTED');
            await room.receipt(peer.actions[0], 'FAILED');
            await room.waitTask(task.taskId, (t) => t.status === 'FAILED');
            failed = task;
            const retry = await ctx.call(
              'POST',
              'node-actions/retry-preview',
              {
                sourceTaskId: failed.taskId,
                nodeIds: [room.a.id],
              },
              200,
            );
            task = await ctx.post('node-actions/execute', {
              previewId: retry.previewId,
              confirmationId: randomUUID(),
            });
            await room.waitTask(task.taskId, (t) => t.nodeTargets[0].status === 'ACCEPTED');
            await room.receipt(peer.actions[1], 'SUCCESS');
            await room.waitTask(task.taskId, (t) => t.status === 'SUCCESS');
          },
          base,
        );
        const identities = () =>
          sql(
            'select node_id,capability_id,purpose,digest,status,revision from node_identities order by node_id',
          );
        const old = await identities();
        assert.equal(old.length, 3);
        for (let pass = 1; pass <= 2; pass++) {
          cli('migrate');
          await serve(tls, async (ctx) => {
            const { a, s, tokens, gateway } = room;
            const routes = async (node) => (await ctx.get('nodes/' + node.id + '/routes')).items[0];
            assert.equal((await routes(server)).routes[0].protocol, 'SSH');
            assert.equal(
              (await sql('select host_key_fingerprint as fp from servers where id=?', server.id))[0]
                .fp,
              fingerprint,
            );
            assert.equal((await routes(a)).routes[0].endpointId, gateway.id);
            assert.equal((await routes(a)).routes[0].externalId, 'slot-a');
            assert.equal((await routes(s)).routes[0].protocol, 'HTTPS');
            assert.deepEqual(await identities(), old);
            const sent = await ctx.get('tasks/' + task.taskId);
            assert.equal(sent.status, 'SUCCESS');
            const source = await ctx.get('tasks/' + failed.taskId);
            assert.equal(source.nodeTargets[0].retryTaskId, task.taskId);
            assert.equal(source.nodeTargets[0].receipts.length, 1);
            assert.equal(sent.sourceTaskId, failed.taskId);
            assert.equal(sent.nodeTargets[0].protocol, 'GATEWAY');
            assert.equal(sent.nodeTargets[0].operationId, peer.actions[1].operationId);
            assert.equal(sent.nodeTargets[0].receipts.length, 1);
            const report = (token) =>
              fetch(ctx.origin + '/api/v1/nodes/' + s.id + '/reports', {
                method: 'POST',
                headers: { authorization: 'Bearer ' + token, 'content-type': 'application/json' },
                body: JSON.stringify({
                  messageId: 'upgrade-' + pass,
                  capability: { key: 'climate.report', version: 1 },
                  observedAt: Date.now(),
                  data: { temperature: 21, humidity: 51 },
                }),
              });
            assert.equal((await report(tokens[a.id])).status, 401);
            assert.equal((await report(tokens[s.id])).status, 200);
            const preview = await ctx.call('POST', 'node-actions/preview', action, 200);
            const run = await ctx.post('node-actions/execute', {
              previewId: preview.previewId,
              confirmationId: randomUUID(),
            });
            const op = await eventually(() => peer.actions[pass + 1]);
            await eventually(
              async () =>
                (await ctx.get('tasks/' + run.taskId)).nodeTargets[0].status === 'ACCEPTED',
            );
            const receipt = (token) =>
              fetch(ctx.origin + '/api/v1/node-actions/' + op.operationId + '/receipt', {
                method: 'POST',
                headers: { authorization: 'Bearer ' + token, 'content-type': 'application/json' },
                body: JSON.stringify({
                  nodeId: a.id,
                  gatewayId: gateway.id,
                  externalId: 'slot-a',
                  capability: action.capability,
                  status: 'SUCCESS',
                }),
              });
            assert.equal((await receipt(tokens[s.id])).status, 401);
            assert.equal((await receipt(tokens[a.id])).status, 200);
            await eventually(
              async () => (await ctx.get('tasks/' + run.taskId)).status === 'SUCCESS',
            );
            assert.equal(peer.actions.length, pass + 2);
          });
        }
        console.log(
          'PASS',
          driver,
          '90e8a404 upgrade and restart, SSH identity, gateway, TLS dispatch, HTTPS report, isolated receipt identities and historical retry evidence',
        );
      }),
    base,
  );
}
async function main() {
  for (const driver of ['sqlite', 'postgres']) await upgrade(driver);
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
