const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { readFile } = require('node:fs/promises');
const { setTimeout: delay } = require('node:timers/promises');
const { withGateway } = require('./gateway-fixture.cjs');

// Execute the public guide in order. Only IDs, revisions, time and the local
// test endpoint are supplied at runtime. No credentials belong in the guide.
withGateway(async ({ call, get, post, origin }, peer) => {
  const guide = await readFile('docs/node-api.md', 'utf8');
  const samples = [...guide.matchAll(/\x60{3}json\r?\n([\s\S]*?)\r?\n\x60{3}/g)].map((m) =>
    JSON.parse(m[1]),
  );
  assert.equal(samples.length, 17);
  const [
    power,
    climate,
    timer,
    sensorType,
    plugType,
    thermometer,
    plug,
    limits,
    group,
    gw,
    binding,
    identity,
    report,
    preview,
    packet,
    receipt,
    retry,
  ] = samples;
  for (const cap of [power, climate, timer]) await post('node-capabilities', cap);
  for (const type of [sensorType, plugType]) await post('node-types', type);
  const s = await post('nodes', thermometer);
  const a = await post('nodes', plug);
  const b = await post('nodes', { ...plug, name: '插座 B' });
  await call('PATCH', 'nodes/' + b.id, limits);
  const rack = await post('node-groups', { ...group, nodeIds: [a.id, b.id] });
  const { id: credentialId } = await post('credentials', {
    name: '临时网关',
    type: 'API_KEY',
    secret: { apiKey: peer.token },
  });
  const { id: gatewayId } = await post('node-gateways', {
    ...gw,
    origin: peer.origin,
    address: peer.address,
    credentialId,
  });
  const revision = async (n) => (await get('nodes/' + n.id)).revision;
  const issue = async (n, body) =>
    (
      await call(
        'POST',
        'nodes/' + n.id + '/identities',
        { ...body, expectedRevision: await revision(n) },
        200,
      )
    ).token;
  const devicePost = async (path, token, data) => {
    const res = await fetch(origin + '/api/v1/' + path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + token },
      body: JSON.stringify(data),
    });
    assert.equal(res.status, 200, path);
    return (await res.json()).data;
  };
  const sent = await devicePost('nodes/' + s.id + '/reports', await issue(s, identity), {
    ...report,
    observedAt: Date.now(),
  });
  assert.equal(sent.messageId, report.messageId);
  let token;
  for (const [node, externalId] of [
    [a, binding.externalId],
    [b, 'slot-b'],
  ]) {
    await call(
      'POST',
      'nodes/' + node.id + '/gateway',
      { ...binding, gatewayId, externalId, expectedRevision: await revision(node) },
      200,
    );
    for (const cap of [power, timer]) {
      const value = await issue(node, { ...identity, id: cap.id, purpose: 'RECEIPT' });
      if (node === a && cap === power) token = value;
    }
  }
  const actions = (await get('node-groups/' + rack.id)).commonActions;
  assert.equal(actions.find((c) => c.id === timer.id).fields[0].max, 30);
  const check = await call(
    'POST',
    'node-actions/preview',
    { ...preview, target: { groupId: rack.id } },
    200,
  );
  peer.respond = (op) => ({ status: op.nodeId === a.id ? 'ACCEPTED' : 'FAILED' });
  const request = { previewId: check.previewId, confirmationId: randomUUID() };
  const { taskId } = await post('node-actions/execute', request);
  assert.equal((await call('POST', 'node-actions/confirmation', request, 200)).taskId, taskId);
  async function waitFor(check) {
    const until = Date.now() + 15000;
    while (Date.now() < until) {
      const task = await get('tasks/' + taskId);
      if (check(task)) return;
      await delay(80);
    }
    throw Error('Expected documented task state');
  }
  await waitFor((t) => t.nodeTargets[0].status === 'ACCEPTED');
  const actual = peer.actions.find((op) => op.nodeId === a.id);
  const operationId = actual.operationId;
  assert.deepEqual(actual, { ...packet, gatewayId, nodeId: a.id, operationId });
  await devicePost('node-actions/' + operationId + '/receipt', token, {
    ...receipt,
    nodeId: a.id,
    gatewayId,
  });
  await waitFor((t) => t.status === 'PARTIAL_FAILED');
  const repeat = await call(
    'POST',
    'node-actions/retry-preview',
    { ...retry, sourceTaskId: taskId, nodeIds: [b.id] },
    200,
  );
  assert.deepEqual(
    repeat.members.map((m) => m.id),
    [b.id],
  );
  assert.equal(peer.actions.length, 2);
  console.log(
    'PASS all 17 documented JSON examples, including parameter mapping, report, receipt and retry preview',
  );
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
