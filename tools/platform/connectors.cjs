const { withNodeApp } = require('../node-management/host.cjs');
const { lab } = require('./mqtt-fixture.cjs');
const assert = require('node:assert/strict');

lab(process.env.TMPDIR || '/tmp', {}, async ({ trust, config, secret }) => {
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
    console.log(
      'PASS MQTT editor, connectivity, live health, pause & resume, 390px, topic validation and redaction',
    );
  }, trust);
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
