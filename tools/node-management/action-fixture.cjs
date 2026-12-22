const assert = require('node:assert/strict');
const { deviceCatalog } = require('./gateway-fixture.cjs');

async function powerRoom(ctx, peer) {
  const { get, post, call } = ctx;
  const device = await deviceCatalog(ctx);
  const a = await device('plug', '插座 A'),
    b = await device('plug', '插座 B'),
    s = await device('sensor', '温湿度计 01');
  const key = await post('credentials', {
    type: 'API_KEY',
    name: '机房网关凭据',
    secret: { apiKey: peer.token },
  });
  const mapping = {
    id: 'power.set',
    version: 1,
    operation: 'relay.set',
    parameters: { on: 'enabled' },
  };
  const gateway = await post('node-gateways', {
    name: '机房网关',
    origin: peer.origin,
    address: peer.address,
    credentialId: key.id,
    operations: [mapping],
  });
  const issue = async (node, id = 'power.set', purpose = 'RECEIPT') => {
    const path = 'nodes/' + node.id;
    const expectedRevision = (await get(path)).revision;
    const data = await call(
      'POST',
      path + '/identities',
      { id, version: 1, purpose, action: 'ISSUE', expectedRevision },
      200,
    );
    return data.token;
  };
  const tokens = {};
  const link = async (node, externalId) => {
    await call(
      'POST',
      'nodes/' + node.id + '/gateway',
      {
        gatewayId: gateway.id,
        externalId,
        expectedRevision: (await get('nodes/' + node.id)).revision,
      },
      200,
    );
    tokens[node.id] = await issue(node);
  };
  await link(a, 'slot-a');
  await link(b, 'slot-b');
  tokens[s.id] = await issue(s, 'climate.report', 'REPORT');
  const rack = await post('node-groups', { name: '机柜供电', nodeIds: [a.id, b.id] });
  async function waitTask(task, check) {
    let latest;
    for (let end = Date.now() + 15000; Date.now() < end;) {
      latest = await get('tasks/' + task);
      if (check(latest)) return latest;
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    throw Error('Timed out waiting for task, last state ' + latest?.status);
  }
  async function receipt(action, status, token = tokens[action.nodeId], code = 200) {
    const { operationId, nodeId, gatewayId, externalId, capability } = action;
    const res = await fetch(ctx.origin + '/api/v1/node-actions/' + operationId + '/receipt', {
      method: 'POST',
      headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' },
      body: JSON.stringify({ nodeId, gatewayId, externalId, capability, status }),
    });
    assert.equal(res.status, code);
    return (await res.json()).data;
  }
  return { device, a, b, s, rack, gateway, mapping, link, issue, tokens, receipt, waitTask };
}
async function installTimer({ post, call, get }, { a, b, gateway, mapping, tokens, issue }) {
  const timer = 'power.offAfter';
  await post('node-capabilities', {
    id: timer,
    name: '定时关闭',
    state: 'PUBLISHED',
    direction: 'ACTION',
    adapter: 'GATEWAY',
    permission: 'OPERATOR',
    batch: true,
    fields: [
      {
        key: 'minutes',
        label: '等待分钟',
        type: 'integer',
        required: true,
        min: 1,
        max: 60,
        unit: '分钟',
      },
    ],
  });
  await call('PATCH', 'node-gateways/' + gateway.id, {
    expectedRevision: gateway.revision,
    operations: [
      mapping,
      { id: timer, version: 1, operation: 'relay.timer', parameters: { minutes: 'delay' } },
    ],
  });
  for (const n of [a, b]) tokens[n.id] = await issue(n);
  async function addTimer(n, min, max) {
    const p = 'nodes/' + n.id;
    await call('PATCH', p, {
      expectedRevision: (await get(p)).revision,
      bindings: [{ id: timer, version: 1, limits: { minutes: { min, max } } }],
    });
    tokens[n.id + '/' + timer] = await issue(n, timer);
  }
  return { timer, addTimer };
}
module.exports = { powerRoom, installTimer };
