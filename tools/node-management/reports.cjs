const assert = require('node:assert/strict');
const { withNodeApp } = require('./host.cjs');
const { deviceCatalog } = require('./gateway-fixture.cjs');
const { account } = require('./fixtures.cjs');

withNodeApp(async (ctx) => {
  const { page, call, post, get, origin, fit, snap } = ctx;
  const create = await deviceCatalog(ctx);
  const sensor = await create('sensor', '机房温湿度 01');
  const path = 'nodes/' + sensor.id,
    route = '/#/nodes?nodeId=' + sensor.id;
  const { token } = await call(
    'POST',
    path + '/identities',
    { id: 'climate.report', version: 1, purpose: 'REPORT', action: 'ISSUE', expectedRevision: 1 },
    200,
  );
  const time = Date.now();
  async function send(messageId, offset, temperature, humidity, status = 200) {
    const res = await fetch(origin + '/api/v1/' + path + '/reports', {
      method: 'POST',
      headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json' },
      body: JSON.stringify({
        messageId,
        capability: { key: 'climate.report', version: 1 },
        observedAt: time + offset,
        data: { temperature, humidity },
      }),
    });
    assert.equal(res.status, status);
    return (await res.json()).data;
  }
  const panel = page.locator('.node-reports');
  await page.goto(route);
  await panel.getByText('从未上报').waitFor();
  assert.equal(await panel.getByRole('img', { name: /趋势/ }).count(), 0);
  assert.equal(await page.getByRole('button', { name: /执行动作|控制节点/ }).count(), 0);
  const first = await send('old', -720000, 20, 49);
  assert.deepEqual(await send('old', -720000, 20, 49), first);
  await send('old', -720000, 20, 44, 409);
  await send('earlier', -780000, 19, 47);
  await send('bad', 0, 19, 101, 400);
  await page.reload();
  await panel.getByText('已过期').waitFor();
  await panel.getByText('20 °C', { exact: true }).waitFor();
  await snap('report-stale');
  console.log(
    'PASS no reading, duplicate ack, conflict, late sample, invalid humidity and stale value',
  );
  await send('mid', -540000, 21, 46);
  await send('warm', -300000, 22.7, 47);
  await send('now', -1000, 23.6, 48);
  await send('delayed', -150000, 21.8, 47);
  await page.goto('/#/nodes');
  const summary = page.locator('.node-last');
  await summary
    .getByText(/23\.6 °C/)
    .first()
    .waitFor();
  assert.match(await summary.innerText(), /48%/);
  await page.getByRole('link', { name: '查看 机房温湿度 01' }).click();
  await panel.getByText('正常', { exact: true }).waitFor();
  for (const v of ['23.6 °C', '48%']) await panel.getByText(v, { exact: true }).waitFor();
  assert.equal(await panel.locator('svg[role=img] circle').count(), 12);
  assert.ok(
    (await panel.locator('svg[role=img]').first().locator('title').allTextContents())
      .at(-1)
      .includes('23.6 °C'),
  );
  await panel.scrollIntoViewIfNeeded();
  await snap('report-current');
  await panel.locator('summary').click();
  assert.equal(await panel.locator('.node-report-log .node-line').count(), 6);
  await page.setViewportSize({ width: 390, height: 860 });
  await fit();
  await snap('report-narrow');
  assert.equal((await get(path)).revision, 2);
  console.log('PASS 23.6 °C and 48% in directory, values, trends and history, 390px');
  for (let i = 0; i < 40; i++) await send('backfill-' + i, -1000000 - i * 60000, 20, 50);
  await page.reload();
  await panel.getByText('较早记录').click();
  await panel.getByText('较新记录').click();
  await panel.getByText('较早记录').waitFor();
  const scoped = await account(ctx, 'scoped-data', 'OPERATOR', true);
  await scoped.page.goto(route);
  await scoped.page.locator('.access-shell').waitFor();
  assert.equal(await scoped.page.locator('.node-reports').count(), 0);
  assert.equal((await scoped.context.request.get('/api/v1/' + path + '/reports')).status(), 403);
  await scoped.context.close();
  const viewer = await account(ctx, 'viewer-data', 'VIEWER');
  await viewer.page.goto(route);
  await viewer.page.locator('.node-reports').getByText('48%', { exact: true }).waitFor();
  assert.equal(await viewer.page.getByText('设备接入与身份').count(), 0);
  await viewer.context.close();
  console.log('PASS historical pagination, viewer read-only, scoped page and API denial');
  const c = await post('node-capabilities', {
    id: 'energy.report',
    name: '电量',
    direction: 'REPORT',
    adapter: 'HTTPS',
    permission: 'DEVICE',
    state: 'PUBLISHED',
    fields: [
      { key: 'on', type: 'boolean', required: true, label: '通电' },
      { key: 'watts', type: 'number', label: '功率', unit: 'W' },
    ],
  });
  await call('PATCH', path, { expectedRevision: 2, bindings: [{ id: c.id, version: 1 }] });
  const second = await call(
    'POST',
    path + '/identities',
    { id: c.id, version: 1, purpose: 'REPORT', action: 'ISSUE', expectedRevision: 3 },
    200,
  );
  const res = await fetch(origin + '/api/v1/' + path + '/reports', {
    method: 'POST',
    headers: { Authorization: 'Bearer ' + second.token, 'Content-Type': 'application/json' },
    body: JSON.stringify({
      messageId: 'partial',
      capability: { key: c.id, version: 1 },
      observedAt: Date.now(),
      data: { on: false },
    }),
  });
  assert.equal(res.status, 200);
  await page.reload();
  await panel.getByLabel('上报能力和版本').selectOption(c.id + '@1');
  await panel.getByText('缺测', { exact: true }).waitFor();
  await panel.getByText('否', { exact: true }).waitFor();
  await fit();
  console.log('PASS missing field distinguished from false and zero');
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
