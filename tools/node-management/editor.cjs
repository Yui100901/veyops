const assert = require('node:assert/strict');
const { withNodeApp } = require('./host.cjs');
const { account, verifyServer } = require('./fixtures.cjs');

async function run(ctx) {
  const { page, get, call, snap, fit } = ctx;
  const button = (name) => page.getByRole('button', { name, exact: true });
  const link = (name) => page.getByRole('link', { name, exact: true });
  const label = (text) => page.getByLabel(text);
  const check = (text) => page.getByRole('checkbox', { name: text });
  const select = (text) => page.getByLabel(text, { exact: true });
  const saved = async (kind) => page.getByText(kind + '已更新', { exact: true }).waitFor();
  const field = async (title, key, name, type, options = {}) => {
    await button('添加' + title).click();
    const row = page.locator('.node-field-box').last();
    await row.getByLabel('字段标识').fill(key);
    await row.getByLabel('显示名称').fill(name);
    await row.getByLabel('字段类型').selectOption(type);
    if (options.required) await row.getByLabel('必填').check();
    if (options.min != null) await row.getByLabel('最小值').fill(String(options.min));
    if (options.max != null) await row.getByLabel('最大值').fill(String(options.max));
    if (options.unit) await row.getByLabel('单位').fill(options.unit);
  };
  async function start(kind, id, name) {
    await button('新建' + kind).press('Enter');
    await label(kind + '名称').fill(name);
    await label(kind + '标识').fill(id);
  }
  async function publish(kind) {
    await check(/立即发布/).check();
    await button('发布' + kind).click();
    await saved(kind);
  }
  await page.goto('/#/nodes');
  await link('类型与能力').press('Enter');
  await button('查看 服务器 v1').click();
  await page.getByText(/系统内置定义受保护/).waitFor();
  assert.equal(await button('删除类型').count(), 0);
  await page.reload();
  await button('分类').click();
  await start('分类', 'office', '办公设备');
  await button('保存').click();
  await saved('分类');
  await button('查看 办公设备').click();
  await button('编辑分类信息').click();
  await label('分类名称').fill('办公区域');
  await button('保存').click();
  await saved('分类');
  await button('查看 办公区域').click();
  await button('删除分类').click();
  await page.getByRole('dialog').getByRole('button', { name: '删除', exact: true }).click();
  await saved('分类');
  assert.equal(
    (await get('node-categories')).some((v) => v.id === 'office'),
    false,
  );
  await button('能力').click();
  await start('能力', 'power.set', '设置通断');
  await check(/整组执行/).check();
  await field('动作参数', 'on', '通电', 'boolean', { required: true });
  await publish('能力');
  await start('能力', 'power.offAfter', '定时关闭');
  await check(/整组执行/).check();
  await field('动作参数', 'minutes', '等待分钟', 'integer', {
    min: 1,
    max: 60,
    unit: '分钟',
    required: true,
  });
  await publish('能力');
  await start('能力', 'climate.report', '上报温湿度');
  await label('能力方向').selectOption('REPORT');
  await field('上报字段', 'temperature', '温度', 'number', { unit: '°C', required: true });
  await field('上报字段', 'humidity', '湿度', 'number', {
    unit: '%',
    min: 0,
    max: 100,
    required: true,
  });
  await label('采样模式').selectOption('DELTA');
  await page.getByText(/仅更新携带的字段/).waitFor();
  await page.locator('.node-property').first().getByLabel('采样周期').fill('30');
  await label('采样模式').selectOption('SNAPSHOT');
  await page.getByText('预览样例上报').click();
  assert.match(await page.locator('.node-code').textContent(), /temperature/);
  await publish('能力');
  await button('类型').click();
  await start('类型', 'plug', '智能插座');
  await check(/设置通断 v1/).check();
  await field('接入字段', 'rated', '额定电流', 'integer', {
    min: 1,
    max: 32,
    unit: 'A',
    required: true,
  });
  await snap('433-field-editor');
  await publish('类型');
  await start('类型', 'sensor', '温湿度计');
  await check(/上报温湿度 v1/).check();
  await check(/· 温度/).check();
  await check(/· 湿度/).check();
  await button('保存草稿').click();
  await saved('类型');
  await button('查看 温湿度计 v1').click();
  await button('发布').click();
  await page.getByRole('dialog').getByRole('button', { name: '发布' }).click();
  await saved('类型');
  console.log('PASS draft, publication, fields, default actions and protected built-ins');
  async function add(type, name) {
    await button('接入节点').click();
    await select('节点类型').selectOption(type + '@1');
    await select('节点名称').fill(name);
    if (type === 'plug') {
      const current = select('额定电流');
      await button('保存节点').click();
      assert.equal(await current.evaluate((e) => e.validity.valueMissing), true);
      await current.fill('35');
      await button('保存节点').click();
      assert.equal(await current.evaluate((e) => e.validity.rangeOverflow), true);
      await current.fill('16');
    }
    await button('保存节点').click();
    await button('编辑节点').waitFor();
    const id = new URLSearchParams(page.url().split('?')[1]).get('nodeId');
    assert.ok(id);
    await page.reload();
    await button('编辑节点').waitFor();
    await link('节点列表').click();
    return id;
  }
  const a = await add('plug', '插座 A');
  const b = await add('plug', '插座 B');
  const s = await add('sensor', '温湿度计 01');
  const sensor = await get('nodes/' + s);
  assert.equal(sensor.bindings[0].direction, 'REPORT');
  assert.equal(sensor.server, undefined);
  await page.goto('/#/nodes?nodeId=' + a);
  await button('添加能力').click();
  await select('能力版本').selectOption('power.offAfter@1');
  await label('实例最大值').fill('30');
  await button('保存能力').click();
  await button('配置 定时关闭').waitFor();
  await page.reload();
  await button('配置 定时关闭').waitFor();
  const av = await get('nodes/' + a);
  assert.equal(av.properties.rated, 16);
  assert.equal(av.bindings.find((x) => x.id === 'power.offAfter').fields[0].max, 30);
  assert.equal((await get('nodes/' + b)).bindings.length, 1);
  await snap('433-instance');
  await page.setViewportSize({ width: 390, height: 800 });
  await fit();
  await snap('433-mobile');
  await link('类型与能力').click();
  await button('查看 智能插座 v1').click();
  await link('插座 A').waitFor();
  await link('插座 B').waitFor();
  assert.equal(await button('删除类型').isDisabled(), true);
  await button('新建版本').click();
  await field('接入字段', 'zone', '区域', 'text');
  await fit();
  await snap('433-field-mobile');
  await publish('类型');
  assert.deepEqual(await get('nodes/' + a), av);
  await page.goto('/#/nodes?nodeId=' + a);
  await button('预览升级至 v2').click();
  await button('确认升级到 v2').waitFor();
  await button('取消').click();
  assert.deepEqual(await get('nodes/' + a), av);
  await button('预览升级至 v2').click();
  await select('区域').fill('东侧');
  await button('确认升级到 v2').click();
  await button('编辑节点').waitFor();
  assert.equal((await get('nodes/' + a)).properties.zone, '东侧');
  assert.equal((await get('nodes/' + b)).typeVersion, 1);
  await button('编辑节点').click();
  await select('节点名称').fill('保留输入');
  const before = await get('nodes/' + a);
  await call('PATCH', 'nodes/' + a, { expectedRevision: before.revision, name: '其他管理员修改' });
  await button('保存修改').click();
  await page.getByText(/节点已更新，表单内容已保留/).waitFor();
  assert.equal(await select('节点名称').inputValue(), '保留输入');
  await button('加载最新版本').click();
  await page.getByRole('heading', { name: '其他管理员修改' }).waitFor();
  console.log(
    'PASS isolated instance settings, constraints, upgrade preview, cancel, conflict, narrow layout',
  );
  await page.setViewportSize({ width: 1360, height: 900 });
  await verifyServer(ctx);
  for (const [name, role, restricted] of [
    ['viewer', 'VIEWER', false],
    ['operator', 'OPERATOR', false],
    ['scoped', 'OPERATOR', true],
  ]) {
    const actor = await account(ctx, name, role, restricted);
    await actor.page.goto('/#/nodes?new=node');
    await actor.page.locator(restricted ? '.access-shell' : '.nodes .node-directory').waitFor();
    assert.equal(await actor.page.getByRole('button', { name: '接入节点' }).count(), 0);
    await actor.page.goto('/#/nodes?nodeId=' + a);
    await actor.page.locator(restricted ? '.access-shell' : '.node-bindings').waitFor();
    assert.equal(await actor.page.getByRole('button', { name: '编辑节点' }).count(), 0);
    assert.equal(
      (
        await actor.context.request.patch('/api/v1/nodes/' + a, {
          data: { name: 'forbidden', expectedRevision: 1 },
        })
      ).status(),
      403,
    );
    await actor.context.close();
  }
  console.log('PASS viewer, operator, scoped deep links and mutation denials');
}
withNodeApp(run).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
