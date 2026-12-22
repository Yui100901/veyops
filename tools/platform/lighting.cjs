const { randomUUID } = require('node:crypto');
const { eventually } = require('./fixture.cjs');
const assert = require('node:assert/strict');

async function defineLights(ctx, { properties = [], action = {}, telemetry = {}, count = 2 } = {}) {
  const { post } = ctx;
  const sensor = 'climate.report',
    dim = 'light.dim';
  const values = [
    { key: 'temperature', label: '温度', unit: '°C', type: 'number', required: true },
    ...properties,
  ];
  await post('node-capabilities', {
    id: dim,
    name: '调光',
    direction: 'ACTION',
    permission: 'OPERATOR',
    adapter: 'INSTANCE',
    state: 'PUBLISHED',
    fields: [
      { key: 'level', label: '亮度', type: 'integer', unit: '%', required: true, min: 0, max: 100 },
    ],
    batch: true,
    ...action,
  });
  await post('node-capabilities', {
    id: sensor,
    name: '环境读数',
    direction: 'REPORT',
    permission: 'DEVICE',
    adapter: 'INSTANCE',
    state: 'PUBLISHED',
    fields: values,
    ...telemetry,
  });
  await post('node-types', {
    id: 'light',
    name: '调光灯',
    categoryId: 'iot',
    state: 'PUBLISHED',
    defaults: [sensor, dim].map((id) => ({ id, version: 1 })),
    summary: values.slice(0, 3).map(({ key }) => ({ id: sensor, key })),
  });
  const devices = [];
  for (let i = 0; i < count; i++) {
    const externalId = 'lamp-' + String.fromCharCode(97 + i);
    const node = await post('nodes', {
      name: '走廊灯 ' + (i + 1),
      typeId: 'light',
      typeVersion: 1,
    });
    devices.push({ ...node, externalId });
  }
  return devices;
}
async function bind(ctx, node, id, routes) {
  const path = 'nodes/' + node.id + '/routes';
  const u = { id, version: 1, expectedRevision: (await ctx.get(path)).revision, routes };
  const p = await ctx.call('POST', path + '/preview', u, 200);
  return ctx.call('PUT', path, { ...u, stamp: p.stamp });
}
async function connectLight(ctx, node, endpointId) {
  const spec = (purpose) => ({ endpointId, externalId: node.externalId, purpose });
  await bind(ctx, node, 'climate.report', [spec('REPORT')]);
  await bind(ctx, node, 'light.dim', [spec('DISPATCH'), spec('RECEIPT')]);
}
const cap = (key) => ({ key, version: 1 });
const sample = (messageId, temperature, other = {}) => ({
  type: 'REPORT',
  messageId,
  capability: cap('climate.report'),
  observedAt: Date.now(),
  data: { temperature },
  ...other,
});
const feedback = (op, status = 'SUCCESS') => ({
  type: 'RECEIPT',
  messageId: randomUUID(),
  capability: cap('light.dim'),
  operationId: op,
  observedAt: Date.now(),
  status,
});
async function dim(ctx, node, level = 80, timeout = 15) {
  const preview = await ctx.call(
    'POST',
    'node-actions/preview',
    {
      target: { nodeId: node.id },
      capability: cap('light.dim'),
      parameters: { level },
      policy: { receiptTimeoutSeconds: timeout },
    },
    200,
  );
  const task = await ctx.post('node-actions/execute', {
    previewId: preview.previewId,
    confirmationId: randomUUID(),
  });
  const get = () => ctx.get('tasks/' + task.taskId);
  const initial = await get();
  assert.equal(initial.nodeTargets.length, 1);
  const wait = (check) =>
    eventually(
      async () => {
        const t = await get();
        return check(t.nodeTargets[0], t) && t;
      },
      timeout * 1000 + 8000,
    );
  return { ...task, op: initial.nodeTargets[0].operationId, get, wait };
}
module.exports = { defineLights, bind, connectLight, sample, feedback, dim };
