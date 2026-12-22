const { withNodeApp } = require('../node-management/host.cjs');
const { lab } = require('./mqtt-fixture.cjs');
const assert = require('node:assert/strict');

const transport = process.argv.includes('--wss') ? { transport: 'WSS', path: '/iot/mqtt' } : {};
lab(process.env.TMPDIR || '/tmp', transport, async ({ trust, config, secret }) => {
  await withNodeApp(async ({ page, fit, post, snap }) => {
    const k = await post('credentials', {
      name: '照明设备',
      type: 'API_KEY',
      secret: { apiKey: secret },
    });
    const button = (name) => page.getByRole('button', { name, exact: true });
    await page.goto('/#/nodes');
    await page.getByRole('link', { name: '协议接入' }).click();
    await button('登记MQTT 连接器').click();
    await page.getByLabel('接入名称').fill('走廊照明');
    await page.getByLabel('接入凭据').selectOption(k.id);
    if (transport.transport === 'WSS') {
      await page.getByLabel('传输方式').selectOption('WSS');
      await page.getByLabel('WebSocket 路径').fill(transport.path);
    }
    await page.getByLabel('Broker 地址').fill(config.origin);
    await page.getByLabel('固定 IP').fill(config.address);
    await page.getByLabel('Broker 用户名').fill(config.username);
    await page.getByText('自定义消息主题').click();
    await fit();
    await snap('create');
    await button('保存接入').click();
    await button('测试连接').click();
    await page.getByText(/连接成功，已验证/).waitFor();
    await page.getByText('已连接', { exact: true }).waitFor({ timeout: 12000 });
    await fit();
    await snap('connected');
    assert.ok(!(await page.locator('body').innerText()).includes(secret));
    await page.setViewportSize({ width: 390, height: 844 });
    await fit();
    await snap('mobile');
    await button('停用').click();
    await button('确认').click();
    await button('启用').waitFor();
    await page.reload();
    await button('启用').click();
    await page.getByText('已连接', { exact: true }).waitFor({ timeout: 12000 });
    await button('编辑').click();
    await page.getByText('自定义消息主题').click();
    await page.getByLabel('属性主题').fill('receipt');
    await button('保存接入').click();
    await page.getByText(/不重复的消息名称/).waitFor();
    await fit();
    await page.reload();
    await button('原生 WSS').click();
    const native = await post('credentials', {
      name: '独立客户端',
      type: 'API_KEY',
      secret: { apiKey: require('node:crypto').randomUUID() },
    });
    await button('登记WSS 客户端').click();
    await page.getByLabel('接入名称').fill('走廊控制器');
    await page.getByLabel('接入凭据').selectOption(native.id);
    await page.getByLabel('设备编号').fill('lamp-a');
    await page.getByLabel('接收下发').check();
    await page.getByLabel('进度与回执').check();
    await fit();
    await button('保存接入').click();
    await page.getByText(/未配置专用 TLS 监听/).waitFor();
    assert.match(
      await page.locator('article code').innerText(),
      /^\/api\/v1\/node-wss\/[a-f0-9-]+\/connect$/,
    );
    await fit();
    await snap('wss');
    console.log('PASS native WSS credential, external identity, purposes and dedicated address');
    console.log(
      'PASS MQTT editor, connectivity, live health, pause & resume, 390px, topic validation and redaction',
    );
  }, trust);
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
