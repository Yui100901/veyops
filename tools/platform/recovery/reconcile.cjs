const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { eventually } = require('../fixture.cjs');

async function report({ origin }, sensor, token, expected) {
  const res = await fetch(origin + '/api/v1/nodes/' + sensor.id + '/reports', {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + token, 'content-type': 'application/json' },
    body: JSON.stringify({
      messageId: randomUUID(),
      observedAt: Date.now(),
      capability: { key: 'climate.report', version: 1 },
      data: { temperature: 25.6, humidity: 47 },
    }),
    signal: AbortSignal.timeout(5000),
  });
  await res.body.cancel();
  assert.equal(res.status, expected);
}

// In this isolated fixture the operator has a trusted, out-of-band list of
// revocations and physical wiring changes. Apply it to every restored copy
// before allowing any traffic. Do not copy bearer tokens out of the incident.
async function restrict(ctx, copy, ref) {
  const { get, call } = ctx;
  const {
    release: r,
    room: { s, b, gateway, tokens },
  } = ref;
  assert.deepEqual(await get(r.access), r.grant);
  await call('PUT', r.access, { ...r.grant, commandServerIds: [] });
  const limited = await get(r.access);
  assert.deepEqual(limited.commandServerIds, []);
  assert.deepEqual(limited.serverIds, r.grant.serverIds);
  const path = 'nodes/' + b.id;
  await call(
    'POST',
    path + '/gateway',
    {
      gatewayId: gateway.id,
      externalId: 'replacement-b',
      expectedRevision: (await get(path)).revision,
    },
    200,
  );
  const [bound] = await copy.sql(
    "select d.external_id,i.status,i.digest from node_gateway_devices d join node_identities i on d.node_id=i.node_id where d.node_id=? and i.purpose='RECEIPT'",
    b.id,
  );
  assert.equal(bound.external_id, 'replacement-b');
  assert.equal(bound.status, 'DISABLED');
  assert.ok(bound.digest === null);
  const sensor = 'nodes/' + s.id;
  const { token } = await call(
    'POST',
    sensor + '/identities',
    {
      id: 'climate.report',
      version: 1,
      purpose: 'REPORT',
      action: 'ROTATE',
      expectedRevision: (await get(sensor)).revision,
    },
    200,
  );
  assert.ok(token && token !== tokens[s.id]);
  await report(ctx, s, tokens[s.id], 401);
  await report(ctx, s, token, 200);
}

async function incident(ctx, copy, ref, peer) {
  await restrict(ctx, copy, ref);
  // Only the live installation may perform this externally visible effect.
  const action = { ...ref.action, target: { nodeId: ref.room.a.id }, parameters: { on: false } };
  const { previewId } = await ctx.call('POST', 'node-actions/preview', action, 200);
  const { taskId } = await ctx.post('node-actions/execute', {
    previewId,
    confirmationId: randomUUID(),
  });
  await eventually(
    async () => (await ctx.get('tasks/' + taskId)).nodeTargets[0].status === 'ACCEPTED',
  );
  assert.equal(peer.actions.length, 3);
  const op = peer.actions[2];
  assert.equal(op.nodeId, ref.room.a.id);
  assert.equal(op.parameters.enabled, false);
  const { operationId, nodeId, gatewayId, externalId, capability } = op;
  const receipt = await fetch(ctx.origin + '/api/v1/node-actions/' + operationId + '/receipt', {
    method: 'POST',
    headers: {
      Authorization: 'Bearer ' + ref.room.tokens[nodeId],
      'Content-Type': 'application/json',
    },
    body: JSON.stringify({ nodeId, gatewayId, externalId, capability, status: 'SUCCESS' }),
    signal: AbortSignal.timeout(5000),
  });
  await receipt.body.cancel();
  assert.equal(receipt.status, 200);
  await eventually(async () => (await ctx.get('tasks/' + taskId)).status === 'SUCCESS');
  return { taskId, operationId };
}

async function reconcile(copy, live, ref, effect) {
  const { operationId, taskId } = effect;
  const receipt = 'select outcome,disposition from node_receipt_evidence where operation_id=?';
  const [row] = await live.sql(receipt, operationId);
  assert.equal(row.outcome, 'SUCCESS');
  assert.equal(row.disposition, 'APPLIED');
  const dispatch =
    "select id from audit_logs where action='node.action.dispatch' and resource_id=?";
  assert.equal((await live.sql(dispatch, taskId)).length, 1);
  assert.deepEqual(await copy.sql(receipt, operationId), []);
  assert.deepEqual(await copy.sql(dispatch, taskId), []);
  const binding = 'select external_id from node_gateway_devices where node_id=?';
  assert.equal((await live.sql(binding, ref.room.b.id))[0].external_id, 'replacement-b');
  assert.equal((await copy.sql(binding, ref.room.b.id))[0].external_id, 'slot-b');
  const sensor = "select revision from node_identities where node_id=? and purpose='REPORT'";
  assert.equal(
    Number((await live.sql(sensor, ref.room.s.id))[0].revision),
    Number((await copy.sql(sensor, ref.room.s.id))[0].revision) + 1,
  );
}

module.exports = { restrict, incident, reconcile };
