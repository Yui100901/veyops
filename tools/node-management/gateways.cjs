const assert = require('node:assert/strict');
const { withGateway, deviceCatalog } = require('./gateway-fixture.cjs');

withGateway(async (ctx, peer) => {
  const { page, post, get, snap, fit } = ctx;
  const button = (name) => page.getByRole('button', { name, exact: true });
  const label = (name) => page.getByLabel(name);
  const device = await deviceCatalog(ctx);
  const plug = await device('plug', '一号插座'),
    sensor = await device('sensor', '机房温湿度');
  const key = await post('credentials', {
    name: '网关下发',
    type: 'API_KEY',
    secret: { apiKey: peer.token },
  });
  await page.goto('/#/credentials');
  await page.getByRole('link', { name: '受管网关' }).click();
  await button('登记网关').click();
  await label('网关名称').fill('南楼');
  await label('HTTPS 源站').fill(peer.origin);
  await label('固定 IP').fill(peer.address);
  await label('下发凭据').selectOption(key.id);
  await label('设置通断 · power.set@1').check();
  await label('操作名').fill('relay.set');
  await label('通电 (on)').fill('enabled');
  await button('保存网关').click();
  await button('测试连接').click();
  await page.getByText(/连接正常/).waitFor();
  assert.equal(peer.health, 1);
  assert.equal(peer.actions.length, 0);
  const [g] = await get('node-gateways');
  assert.equal(g.operations[0].parameters.on, 'enabled');
  assert.ok(!JSON.stringify(g).includes(peer.token));
  await snap('gateway');
  console.log('PASS gateway registration, static mapping, verified TLS, health-only probe');
  await page.goto('/#/nodes?nodeId=' + plug.id);
  await label('控制网关').selectOption(g.id);
  await label('外部设备编号').fill('relay-01');
  await button('绑定网关').click();
  await button('确认').click();
  async function token(name) {
    await button(name).click();
    await button('确认').click();
    const value = await page.locator('dialog .node-one-time').innerText();
    assert.ok(/^vn[cr]_[0-9a-f]{64}$/.test(value), 'Unexpected device token format');
    await button('已保存，关闭').click();
    assert.equal(await page.locator('.node-one-time').count(), 0);
    return value;
  }
  const receipt = await token('发放回执令牌');
  const rotated = await token('轮换回执令牌');
  assert.ok(receipt !== rotated);
  await page.reload();
  await button('停用回执令牌').waitFor();
  await page.getByText('接入线路', { exact: true }).click();
  await page.getByText(/下发 · GATEWAY · relay-01/).waitFor();
  await page.getByText(/回执 · HTTPS/).waitFor();
  for (const s of [receipt, rotated])
    assert.ok(!JSON.stringify(await get('nodes/' + plug.id + '/access')).includes(s));
  await page.setViewportSize({ width: 390, height: 860 });
  await fit();
  await snap('gateway-identity');
  await page.getByText('关联资源', { exact: true }).click();
  await page.getByRole('link', { name: 'HTTPS 网关 · 南楼' }).click();
  await page.getByText('查看全部网关').waitFor();
  await page.getByText('关联资源', { exact: true }).click();
  await page.getByRole('link', { name: '节点 · 一号插座' }).click();
  await button('解除绑定').click();
  await button('确认').click();
  await button('绑定网关').waitFor();
  assert.equal((await get('nodes/' + plug.id + '/access')).identities[0].status, 'DISABLED');
  await page.goto('/#/nodes?nodeId=' + sensor.id);
  await button('发放上报令牌').waitFor();
  assert.equal(await label('控制网关').count(), 0);
  const report = await token('发放上报令牌');
  assert.ok(report.startsWith('vnr_'));
  assert.ok(!JSON.stringify(await get('nodes/' + sensor.id + '/access')).includes(report));
  await button('停用上报令牌').click();
  await button('确认').click();
  await button('发放上报令牌').waitFor();
  await fit();
  await page.goto('/#/nodes?tab=gateways');
  await button('停用').click();
  await button('确认').click();
  await button('启用').waitFor();
  await fit();
  assert.equal(peer.actions.length, 0);
  console.log(
    'PASS binding, rotation, one-time display, detach, direct report identity, revocation and narrow layout',
  );
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
