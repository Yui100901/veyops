const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { join } = require('node:path');
const { withGateway } = require('./gateway-fixture.cjs');
const { powerRoom } = require('./action-fixture.cjs');

withGateway(async (ctx, peer) => {
  const { get, call, post, data } = ctx;
  const { a, b, s, rack, tokens, receipt, waitTask } = await powerRoom(ctx, peer);
  peer.respond = (action) => ({ status: action.nodeId === a.id ? 'SUCCESS' : 'ACCEPTED' });
  const preview = await call(
    'POST',
    'node-actions/preview',
    {
      target: { groupId: rack.id },
      capability: { key: 'power.set', version: 1 },
      parameters: { on: true },
    },
    200,
  );
  assert.deepEqual(
    preview.members.map((v) => v.id),
    [a.id, b.id],
  );
  const req = { previewId: preview.previewId, confirmationId: randomUUID() };
  const task = await post('node-actions/execute', req);
  assert.equal(task.taskType, 'NODE_ACTION');
  assert.equal((await post('node-actions/execute', req)).taskId, task.taskId);
  await waitTask(
    task.taskId,
    (t) => t.nodeTargets[1].status === 'ACCEPTED' && t.nodeTargets[0].status === 'SUCCESS',
  );
  execFileSync(process.env.VEYOPS_NODE_BINARY, ['check-standalone'], {
    env: {
      ...process.env,
      DATABASE_CLIENT: 'sqlite',
      DATABASE_PATH: join(data, 'app.db'),
      DATA_DIR: data,
    },
  });
  const pending = peer.actions.find((v) => v.nodeId === b.id);
  assert.deepEqual(pending.parameters, { enabled: true });
  assert.equal(pending.operation, 'relay.set');
  await receipt(pending, 'SUCCESS', tokens[s.id], 401);
  await receipt(pending, 'SUCCESS', tokens[a.id], 401);
  const first = await receipt(pending, 'FAILED');
  assert.deepEqual(await receipt(pending, 'FAILED'), first);
  await receipt(pending, 'SUCCESS', tokens[b.id], 409);
  const ended = await waitTask(task.taskId, (t) => t.status === 'PARTIAL_FAILED');
  assert.equal(ended.result.failed, 1);
  assert.equal(ended.result.success, 1);
  assert.equal(ended.nodeTargets[1].receipts.length, 2);
  assert.equal(peer.actions.length, 2);
  for (const secret of [peer.token, ...Object.values(tokens)]) {
    assert.ok(
      !JSON.stringify([
        preview,
        ended,
        await get('tasks/center'),
        await get('node-gateways'),
      ]).includes(secret),
    );
  }
  console.log(
    'PASS standalone readiness and handoff, real HTTPS dispatch, identity isolation, duplicate and conflicting receipts, partial outcome',
  );
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
