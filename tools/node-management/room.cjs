const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { powerRoom, installTimer } = require('./action-fixture.cjs');

const power = (groupId, key = 'power.set', parameters = { on: true }) => ({
  target: { groupId },
  capability: { key, version: 1 },
  parameters,
});
const confirm = (p) => ({ previewId: p.previewId, confirmationId: randomUUID() });

async function sample(ctx, state) {
  const { page, get, origin } = ctx;
  const { s, tokens } = state;
  const path = 'nodes/' + s.id + '/reports';
  const epoch = Date.now();
  async function send(messageId, offset, temperature) {
    const res = await fetch(origin + '/api/v1/' + path, {
      method: 'POST',
      headers: { Authorization: 'Bearer ' + tokens[s.id], 'Content-Type': 'application/json' },
      body: JSON.stringify({
        messageId,
        observedAt: epoch - offset,
        capability: { key: 'climate.report', version: 1 },
        data: { temperature, humidity: 48 },
      }),
    });
    assert.equal(res.status, 200);
    return (await res.json()).data;
  }
  assert.deepEqual(await send('old', 800000, 20), await send('old', 800000, 20));
  await send('older', 900000, 19);
  await page.goto('/#/nodes?nodeId=' + s.id);
  await page.locator('.node-reports').getByText('已过期').waitFor();
  await send('now', 500, 23.6);
  await send('delayed', 120000, 22);
  const history = await get(path);
  assert.equal(history.items.length, 4);
  assert.equal(history.series[0].data.temperature, 23.6);
  await page.reload();
  await page.locator('.node-reports').getByText('23.6 °C', { exact: true }).waitFor();
}

async function createRoom(ctx, room, ref) {
  const { driver, peer } = room;
  const { get, post, call, page, fit, snap } = ctx;
  const state = await powerRoom(ctx, peer);
  const { a, b, s, rack, link, device } = state;
  const group = (name, nodeIds) => post('node-groups', { name, nodeIds });
  const full = await group('一号机房', [...ref.servers, a.id, b.id, s.id]);
  state.full = full;
  const environment = await group('环境监测', [s.id]),
    empty = await group('待接入', []);
  const route = '/#/nodes?groupId=' + full.id;
  await page.goto(route);
  // Types were published by a separate API client while the old deep link was open.
  await page.locator('.nodes .page-heading').getByRole('button', { name: '刷新数据' }).click();
  await page.getByText('当前显示 5 个 · 匹配 5 个 · 全组 5 个').waitFor();
  await snap('440-' + driver + '-room');
  await page.getByLabel('分类', { exact: true }).selectOption('compute');
  await page.getByText('当前显示 2 个 · 匹配 2 个 · 全组 5 个').waitFor();
  await page.getByText('混合组不能整组控制').waitFor();
  assert.equal(await page.getByRole('button', { name: '整组控制' }).count(), 0);
  await page.getByLabel('分类', { exact: true }).selectOption('iot');
  await page.getByLabel('类型', { exact: true }).selectOption('plug');
  await page.getByText('当前显示 2 个 · 匹配 2 个 · 全组 5 个').waitFor();
  await page.getByRole('link', { name: '插座 A', exact: true }).waitFor();
  await page.setViewportSize({ width: 390, height: 844 });
  await fit();
  await sample(ctx, state);
  await fit();

  // The second type is a control-only device with exactly the same action
  // key and version as a plug. Both endpoints are genuinely ready.
  await post('node-types', {
    id: 'switch',
    name: '继电器',
    categoryId: 'iot',
    state: 'PUBLISHED',
    defaults: [{ id: 'power.set', version: 1 }],
  });
  const relay = await device('switch', '仅控制对象');
  await link(relay, 'relay-c');
  const sameKey = await group('不同类型同动作', [a.id, relay.id]);
  await call('POST', 'node-actions/preview', { ...power(''), target: { nodeId: relay.id } }, 200);
  const { timer, addTimer } = await installTimer(ctx, state);
  // Changing the gateway's operation map invalidates previous receipt grants.
  state.tokens[relay.id] = await state.issue(relay);
  await addTimer(a, 1, 60);
  const getRack = () => get('node-groups/' + rack.id);
  assert.deepEqual(
    (await getRack()).commonActions.map((a) => a.id),
    ['power.set'],
  );
  const timerOnly = await device('plug', '只启用定时');
  await call('PATCH', 'nodes/' + timerOnly.id, {
    expectedRevision: timerOnly.revision,
    bindings: [
      { id: 'power.set', version: 1, enabled: false },
      { id: timer, version: 1 },
    ],
  });
  const noShared = await group('无共同动作', [timerOnly.id, b.id]);
  const before = (await get('tasks')).length;
  for (const [g, why] of [
    [full, 'MIXED_TYPES'],
    [sameKey, 'MIXED_TYPES'],
    [environment, 'NO_COMMON_ACTION'],
    [empty, 'EMPTY_GROUP'],
    [noShared, 'NO_COMMON_ACTION'],
  ]) {
    const stored = await get('node-groups/' + g.id);
    assert.equal(stored.canControl, false);
    assert.ok(stored.blockedReasons.includes(why));
    const rejected = await call('POST', 'node-actions/preview', power(g.id), 409);
    assert.equal(rejected.details.reason, why);
  }
  await call('POST', 'commands/preview', { groupIds: [full.id] }, 400);
  await call('POST', 'maintenance-windows/preview', { scopeType: 'GROUP', scopeId: full.id }, 400);
  await call(
    'POST',
    'operation-schedules/preview',
    {
      name: '无效混合组',
      kind: 'OPERATION_PLAN',
      sourceId: ref.plan,
      sourceVersion: 1,
      target: { groupIds: [full.id] },
      timing: { type: 'INTERVAL', timeZone: 'UTC', intervalSeconds: 3600 },
      requireConfirmation: true,
    },
    400,
  );
  await call('POST', 'node-actions/preview', power(rack.id, timer, { minutes: 5 }), 409);
  await addTimer(b, 1, 30);
  const range = (await getRack()).commonActions.find((a) => a.id === timer).fields[0];
  assert.deepEqual([range.min, range.max], [1, 30]);
  await call('POST', 'node-actions/preview', power(rack.id, timer, { minutes: 31 }), 400);
  await call('POST', 'node-actions/preview', power(rack.id, timer, { minutes: 30 }), 200);
  assert.equal((await get('tasks')).length, before);
  assert.equal(peer.actions.length, 0);
  console.log(
    'PASS',
    driver,
    'five-member room, late and stale telemetry, common 1–30, mixed, empty, report-only and disjoint groups, zero dispatch',
  );
  return state;
}

async function reviewSchedule(ctx, room, ref, state) {
  const { get, call } = ctx;
  const path = 'node-groups/' + ref.web;
  const web = await get(path);
  const cmd = await call(
    'POST',
    'node-actions/preview',
    power(web.id, 'server.exec', { command: 'printf must-not-run' }),
    200,
  );
  const patch = {
    name: web.name,
    expectedRevision: web.revision,
    nodeIds: [...web.nodeIds, state.s.id],
  };
  const impact = await call('POST', path + '/impact', patch, 200);
  assert.ok(impact.confirmationRequired);
  assert.ok(impact.schedules.length && impact.projects.length && impact.baselines.length);
  await call('PATCH', path, patch, 409);
  const mixed = await call('PATCH', path + '?impactHash=' + impact.impactHash, patch);
  await call('POST', 'node-actions/execute', confirm(cmd), 409);
  await call('POST', 'commands/preview', { projectIds: [ref.project] }, 400);
  await call('POST', 'commands/preview', { environmentIds: [ref.environment] }, 400);
  await call('POST', 'configuration-inspections', { groupId: web.id }, 400);
  const restore = { name: web.name, expectedRevision: mixed.revision, nodeIds: web.nodeIds };
  const back = await call('POST', path + '/impact', restore, 200);
  await call('PATCH', path + '?impactHash=' + back.impactHash, restore);
  const schedule = (await get('operation-schedules')).find((r) => r.id === ref.schedule);
  assert.equal(schedule.status, 'PAUSED');
  assert.ok(room.hosts.every((h) => h.dispatched.every((c) => !c.includes('must-not-run'))));
  console.log(
    'PASS',
    room.driver,
    'preview invalidation, reference impact, schedule paused after restoring membership',
  );
}

async function captureRunning(ctx, room, state) {
  const { a, b, rack, waitTask, receipt } = state;
  const { current, backup, peer, driver } = room;
  const { call, post } = ctx;
  peer.respond = (op) => ({ status: op.nodeId === a.id ? 'SUCCESS' : 'FAILED' });
  const initial = await post(
    'node-actions/execute',
    confirm(await call('POST', 'node-actions/preview', power(rack.id), 200)),
  );
  await waitTask(initial.taskId, (t) => t.status === 'PARTIAL_FAILED');
  assert.deepEqual(peer.actions.map((op) => op.nodeId).sort(), [a.id, b.id].sort());
  const request = confirm(
    await call(
      'POST',
      'node-actions/retry-preview',
      { sourceTaskId: initial.taskId, nodeIds: [b.id] },
      200,
    ),
  );
  peer.respond = () => ({ status: 'ACCEPTED' });
  const pending = await post('node-actions/execute', request);
  await waitTask(pending.taskId, (t) => t.nodeTargets[0].status === 'ACCEPTED');
  const op = peer.actions[2];
  assert.equal(op.nodeId, b.id);
  let archive;
  try {
    archive = backup('upgrade', current, 'during-receipt');
  } finally {
    // End the source run cleanly. The copy predates this receipt.
    await receipt(op, 'SUCCESS');
    await waitTask(pending.taskId, (t) => t.status === 'SUCCESS');
  }
  assert.equal(peer.actions.length, 3);
  console.log('PASS', driver, 'verified backup taken after dispatch and before the receipt');
  return { archive, initial, pending, request, op };
}
module.exports = { createRoom, reviewSchedule, captureRunning };
