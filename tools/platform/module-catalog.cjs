const assert = require('node:assert/strict');
const { withNodeApp } = require('../node-management/host.cjs');
const { graph, publish } = require('./flow-fixture.cjs');
const { change } = require('./module-lifecycle.cjs');

async function catalog(ctx) {
  const { page, post, get, call, snap, fit } = ctx;
  page.setDefaultTimeout(12500);
  const project = await post('projects', { name: '编排演练', slug: 'module-flows' });
  const base = 'projects/' + project.id + '/execution-graph';
  const definition = graph(
    [
      ['start', 'START', '打包入口'],
      ['build', 'BUILD', '打包项目', { build: { buildCommand: 'true' } }],
      ['end', 'END', '打包结束'],
    ],
    [
      ['start', 'build'],
      ['build', 'end'],
    ],
  );
  await publish(ctx, base, definition);
  const url = '/#/' + base + '?pane=draft&node=build';
  await page.goto(url);
  const quick = page.getByRole('button', { name: '快速创建部署草稿', exact: true });
  await quick.waitFor();
  const saved = await get(base);
  const stop = await change(ctx, 'delivery', 'DISABLE', 'DISABLED');
  assert.equal(stop.impact.counts.FLOW, 1);
  assert.equal(stop.impact.counts.DRAFT, 1);
  await page.getByText(/草稿只读.*未启用步骤提供模块 delivery/).waitFor();
  assert.equal(await quick.count(), 0);
  await snap('unavailable');
  assert.equal((await get(base + '/catalog')).flowTemplates.length, 0);
  await call('POST', base + '/draft/templates/expand', { templateId: 'MINIMAL_CI_CD' }, 409);
  assert.deepEqual((await get(base)).draft, saved.draft);
  assert.equal((await get(base)).revision, saved.revision);
  await change(ctx, 'delivery', 'ENABLE', 'ENABLED');
  await quick.waitFor();
  assert.equal((await get(base + '/catalog')).flowTemplates.length, 2);
  assert.ok(page.url().endsWith(url));
  const updated = page.waitForResponse(
    async (r) =>
      r.url().endsWith('/execution-graph/catalog') &&
      (await r.json()).data?.steps?.some((s) => s.type === 'RESOURCE_ACTION' && s.unavailable),
  );
  await change(ctx, 'actions', 'DISABLE', 'DISABLED');
  const catalog = await get(base + '/catalog');
  assert.match(catalog.steps.find((s) => s.type === 'RESOURCE_ACTION').unavailable, /actions/);
  await updated;
  await page.getByText('更多节点', { exact: true }).first().click();
  const available = page.getByRole('button', { name: '记录日志', exact: true }).first();
  await available.waitFor();
  const action = page.getByRole('button', { name: '执行资源行为', exact: true });
  assert.equal(await action.count(), 0);
  await change(ctx, 'actions', 'ENABLE', 'ENABLED');
  await action.first().waitFor();
  await fit();
  console.log(
    'PASS original draft read-only with exact provider, template and palette refresh, recovery without mutation',
  );
}

async function minimal({ page, fit, snap }) {
  const unavailable = [];
  page.on('response', (r) => {
    if (r.url().includes('/api/') && r.status() >= 400) unavailable.push([r.status(), r.url()]);
  });
  await page.goto('/#/overview');
  await page.getByText('最近任务', { exact: true }).waitFor();
  await page.waitForLoadState('networkidle');
  assert.equal(
    await page
      .locator(
        'a[href="#/projects"],a[href="#/servers"],a[href="#/deployments"],a[href="#/notifications"],a[href="#/operations"]',
      )
      .count(),
    0,
  );
  await page.goto('/#/settings');
  await page.getByText('安全基础', { exact: true }).waitFor();
  assert.equal(
    await page.locator('a[href="#/settings/git-sources"],a[href="#/settings/smtp"]').count(),
    0,
  );
  await page.goto('/#/tasks');
  await page.getByText('还没有执行任务', { exact: true }).waitFor();
  assert.equal(await page.locator('a[href^="#/operations"]').count(), 0);
  await page.goto('/#/modules?id=mqtt');
  await page.getByText('修改安装清单并重启后可启用', { exact: true }).waitFor();
  assert.equal(await page.getByRole('button', { name: /预检/ }).count(), 0);
  await fit();
  await snap('minimal');
  assert.deepEqual(unavailable, []);
  console.log(
    'PASS core and access only, no missing API or disabled shortcuts in dashboard, settings, task center and module administration',
  );
}
(async () => {
  await withNodeApp(minimal, { VEYOPS_MODULES: 'core,access' });
  await withNodeApp(catalog);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
