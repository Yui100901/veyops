const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { withNodeApp } = require('./host.cjs');
const { account } = require('./fixtures.cjs');
async function directory(ctx) {
  const { get, post, page, fit, snap } = ctx;
  const button = (name) => page.getByRole('button', { name, exact: true });
  const link = (name) => page.getByRole('link', { name, exact: true });
  const label = (name) => page.getByLabel(name, { exact: true });
  const rows = page.locator('.node-dir-row:not(.node-dir-head)');
  const count = async (n) => {
    await page.getByText('共 ' + n + ' 个节点', { exact: true }).waitFor();
  };
  const cred = await post('credentials', {
    type: 'SSH_PASSWORD',
    name: '隔离 SSH',
    secret: { password: randomUUID() },
  });
  const server = async (i) =>
    (
      await post('servers', {
        name: 'Web 0' + i,
        host: '192.0.2.' + i,
        port: 22,
        username: 'deploy',
        tags: ['东区'],
        hostKeyFingerprint: 'a'.repeat(64),
        credentialId: cred.id,
      })
    ).id;
  const [s1, s2] = [await server(1), await server(2)];
  await post('node-capabilities', {
    id: 'power.set',
    name: '设置通断',
    direction: 'ACTION',
    adapter: 'GATEWAY',
    permission: 'OPERATOR',
    batch: true,
    state: 'PUBLISHED',
    fields: [{ key: 'on', label: '通电', type: 'boolean', required: true }],
  });
  await post('node-types', {
    id: 'plug',
    name: '智能插座',
    categoryId: 'iot',
    state: 'PUBLISHED',
    defaults: [{ id: 'power.set', version: 1 }],
  });
  await post('node-types', {
    id: 'weather',
    name: '温湿度计',
    categoryId: 'iot',
    state: 'PUBLISHED',
  });
  const device = async (name, typeId, tags, extra = {}) =>
    (await post('nodes', { name, typeId, tags, typeVersion: 1, ...extra })).id;
  const a = await device('插座 A', 'plug', ['东区', '供电']);
  const b = await device('插座 B', 'plug', ['西区', '供电']);
  const c = await device('温湿度计 01', 'weather', ['西区'], { state: 'PAUSED' });
  const group = async (name, nodeIds) => (await post('node-groups', { name, nodeIds })).id;
  const room = await group('一号机房', [s1, s2, a, b, c]);
  const power = await group('供电组', [a, b]);
  const web = await group('纯服务器', [s1, s2]);
  await group('预留组', []);
  await group('单个插座', [a]);
  const roomPath = '/#/nodes?groupId=' + room;
  await page.goto(roomPath);
  await count(5);
  assert.equal(await rows.count(), 5);
  await page.getByText('混合组不能整组控制', { exact: true }).waitFor();
  await fit();
  await snap('434-directory');
  await label('分类').selectOption('compute');
  await count(2);
  await page.getByText('当前显示 2 个 · 匹配 2 个 · 全组 5 个').waitFor();
  await page.getByText('混合组不能整组控制').waitFor();
  assert.equal(await link('查看全组').getAttribute('href'), '#/nodes?groupId=' + room);
  await label('类型').selectOption('server');
  await label('分类').selectOption('iot');
  await count(3);
  assert.equal(await label('类型').inputValue(), '');
  await label('类型').selectOption('plug');
  await count(2);
  assert.match(page.url(), /typeId=plug/);
  await page.reload();
  await count(2);
  assert.equal(await label('类型').inputValue(), 'plug');
  await label('标签').fill('供电，东区');
  await label('关键词').fill('插座');
  await button('筛选').press('Enter');
  await count(1);
  await link('插座 A').click();
  await button('编辑节点').waitFor();
  await page.goBack();
  await count(1);
  assert.equal(await label('标签').inputValue(), '供电，东区');
  await label('管理状态').selectOption('PAUSED');
  await count(0);
  await page.getByText('没有匹配的节点').waitFor();
  await button('清空筛选').click();
  await count(5);
  assert.equal(await rows.count(), 5);
  await label('节点组').selectOption('ungrouped');
  await count(0);
  await page.goto(roomPath + '&pageSize=2');
  await page.getByText('1 / 3', { exact: true }).waitFor();
  await button('下一页').click();
  await page.getByText('2 / 3', { exact: true }).waitFor();
  assert.equal(await rows.count(), 2);
  await page.getByText('混合组不能整组控制').waitFor();
  await page.setViewportSize({ width: 390, height: 820 });
  await fit();
  await snap('434-mobile');
  await button('编辑节点组').click();
  await page.getByText('组内成员 · 5 / 100').waitFor();
  await label('搜索可选节点').fill('温湿度计 01');
  await button('上移 插座 A').click();
  await button('移出 插座 B').click();
  await button('预览并保存').click();
  await page.getByText(/顺序已调整/).waitFor();
  await button('返回修改').click();
  await button('取消').click();
  assert.deepEqual((await get('node-groups/' + room)).nodeIds, [s1, s2, a, b, c]);
  await fit();
  await page.setViewportSize({ width: 1360, height: 920 });
  console.log(
    'PASS intersection filters, complete group banner, refresh, back, paging, keyboard, narrow and cancel',
  );
  await page.goto('/#/nodes?tab=groups');
  await link('预留组').click();
  await page.getByText('此组暂无成员').waitFor();
  await link('节点组').click();
  await link('单个插座').click();
  await page.getByText('同类型组', { exact: true }).waitFor();
  await link('节点组').click();
  await button('新建节点组').click();
  await page.getByLabel('节点组名称').fill('跨类型组');
  await button('添加 插座 A').click();
  await label('搜索可选节点').fill('Web 02');
  await button('添加 Web 02').click();
  await button('上移 Web 02').click();
  await button('创建节点组').click();
  await link('跨类型组').waitFor();
  const mixed = (await get('node-groups')).find((g) => g.name === '跨类型组');
  assert.deepEqual(mixed.nodeIds, [s2, a]);
  await button('编辑 供电组').click();
  await button('添加 温湿度计 01').click();
  await button('预览并保存').click();
  await button('确认并保存').click();
  await link('供电组').waitFor();
  assert.equal((await get('node-groups/' + power)).composition, 'MIXED');
  await page.goto('/#/servers?groupId=' + room);
  await count(5);
  assert.ok(page.url().includes('nodes?groupId=' + room));
  await page.goto('/#/servers?groupId=' + web);
  await page.getByRole('heading', { name: '纯服务器' }).waitFor();
  const pid = randomUUID();
  await page.goto(
    '/#/servers?' +
      new URLSearchParams({
        serverId: s1,
        panel: 'metrics',
        projectId: pid,
        returnPath: '/projects/' + pid + '/execution-graph',
      }),
  );
  await button('资源监控').waitFor();
  assert.equal(await button('资源监控').getAttribute('aria-pressed'), 'true');
  assert.equal(
    await link('← 返回来源').getAttribute('href'),
    '#/projects/' + pid + '/execution-graph',
  );
  await page.goto('/#/servers?new=group');
  await page.getByRole('heading', { name: '创建服务器分组' }).waitFor();
  await page.goto('/#/nodes');
  await count(5);
  await button('全局资源搜索').click();
  await label('搜索关键词').fill('一号机房');
  await page.getByRole('listbox').getByRole('option').filter({ hasText: '一号机房' }).waitFor();
  await label('搜索关键词').press('Enter');
  await count(5);
  await page.getByText('混合组不能整组控制').waitFor();
  await button('全局资源搜索').click();
  await label('资源类型').selectOption('NODE');
  await label('搜索关键词').fill('温湿度计 01');
  await page.getByRole('listbox').getByRole('option').filter({ hasText: '温湿度计 01' }).waitFor();
  await label('搜索关键词').press('Enter');
  await button('编辑节点').waitFor();
  assert.match(page.url(), new RegExp(c));
  console.log('PASS mixed groups, order, save, search, deep links, monitoring and project origin');
  const offline = /\/api\/v1\/nodes\?/;
  await page.route(offline, (route) => route.abort());
  await page.goto('/#/nodes?groupId=' + web);
  await button('重试').waitFor();
  await page.unroute(offline);
  await button('重试').click();
  await count(2);
  const plan = await post('operation-plans', {
    name: '机房巡检',
    steps: [{ name: '核对', command: 'true' }],
  });
  const config = {
    name: '夜间巡检',
    kind: 'OPERATION_PLAN',
    sourceId: plan.id,
    sourceVersion: 1,
    target: { groupIds: [web] },
    timing: { type: 'INTERVAL', timeZone: 'UTC', intervalSeconds: 3600 },
    requireConfirmation: true,
  };
  const approval = await post('operation-schedules/preview', config);
  const schedule = await post('operation-schedules', {
    ...config,
    expectedConfigurationHash: approval.configurationHash,
    enabled: true,
  });
  await button('编辑节点组').click();
  await button('添加 温湿度计 01').click();
  await button('预览并保存').click();
  await page.getByText(/计划「夜间巡检」将暂停/).waitFor();
  await snap('434-impact');
  await button('返回修改').click();
  assert.equal(
    (await get('operation-schedules')).find((s) => s.id === schedule.id).status,
    'ENABLED',
  );
  await button('预览并保存').click();
  await button('确认并保存').click();
  await page.getByText('混合组不能整组控制').waitFor();
  const paused = (await get('operation-schedules')).find((s) => s.id === schedule.id);
  assert.equal(paused.status, 'PAUSED');
  console.log('PASS preview cancel, confirmation and paused schedule');
  const actor = await account(ctx, 'limited', 'OPERATOR', true);
  assert.equal((await actor.context.request.get('/api/v1/search?q=Web&kind=NODE')).status(), 403);
  assert.equal((await actor.context.request.get('/api/v1/resources/search?q=Web')).status(), 403);
  assert.equal(
    (
      await actor.context.request.post('/api/v1/resources/resolve', {
        data: { refs: [{ module: 'nodes', kind: 'NODE', id: s1 }] },
      })
    ).status(),
    403,
  );
  await actor.context.close();
  console.log('PASS retry and scoped search denial');
}
withNodeApp(directory).catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
