const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { withNodeSession } = require('../node-management/host.cjs');
const { account } = require('../node-management/fixtures.cjs');
const { fixture, eventually } = require('./fixture.cjs');
const { lab } = require('./mqtt-fixture.cjs');
const { setup, change, online, preflight } = require('./module-lifecycle.cjs');
const { authorize } = require('./flow-grants.cjs');
const { dim, feedback } = require('./lighting.cjs');

const button = (page, name) => page.getByRole('button', { name, exact: true });
async function permission(ctx) {
  for (const [username, restricted] of [
    ['viewer', true],
    ['non-admin', false],
  ]) {
    const { context, page } = await account(ctx, username, 'VIEWER', restricted);
    try {
      for (const path of ['manage', 'changes/1', 'preflight', 'apply']) {
        const res = await context.request.fetch('/api/v1/modules/' + path, {
          method: ['preflight', 'apply'].includes(path) ? 'POST' : 'GET',
          data: { module: 'mqtt', action: 'DISABLE' },
        });
        assert.equal(res.status(), 403, path);
        assert.doesNotMatch(await res.text(), /走廊灯|接入北区|北区接入|会客室/);
      }
      await page.goto('/#/modules?id=mqtt');
      await page.waitForLoadState('networkidle');
      assert.equal(await page.locator('.mod-console, a[href="#/modules"]').count(), 0);
      assert.doesNotMatch(
        await page.locator('body').innerText(),
        /走廊灯|北区接入|会客室|预检停用/,
      );
    } finally {
      await context.close();
    }
  }
}
async function verify(ctx, station, driver) {
  const { page, get, post, call, context, snap, fit } = ctx;
  const { config, secret, open } = station;
  const { a, b, endpoint, key } = await setup(ctx, secret, config);
  const device = await open(a.externalId);
  const add = async (name, slug, node) => {
    const project = await post('projects', { name, slug });
    await authorize(ctx, project.id, {
      ref: { module: 'nodes', kind: 'NODE', id: node.id },
      purpose: 'READ',
      capability: { id: 'climate.report', version: 1 },
      fields: ['temperature'],
    });
    return project;
  };
  const project = await add('会客室', 'reception', a);
  const base = 'projects/' + project.id + '/execution-graph';
  const bookmark = await context.newPage();
  bookmark.setDefaultTimeout(11500);
  const url = '/#/nodes?tab=connectors&protocol=mqtt&endpointId=' + endpoint.id;
  await bookmark.goto(url);
  const target = bookmark.locator('article[aria-current="location"]');
  await target.waitFor();
  await page.goto('/#/modules?id=mqtt');
  await button(page, '预检停用').waitFor();
  await snap('modules-' + driver);
  await fit();
  const preview = () => button(page, '预检停用').click();
  const dialog = page.getByRole('dialog');
  const ack = dialog.getByRole('checkbox');
  const confirm = button(dialog, '确认停用');
  const accepted = await dim(ctx, a, 77, 120);
  assert.equal((await device.command()).command.operationId, accepted.op);
  assert.ok(await device.publish(feedback(accepted.op, 'ACCEPTED')));
  await accepted.wait((t) => t.status === 'ACCEPTED');
  const stale = await call(
    'POST',
    'node-actions/preview',
    {
      target: { nodeId: b.id },
      capability: { key: 'light.dim', version: 1 },
      parameters: { level: 65 },
    },
    200,
  );
  await preview();
  await dialog.getByText('待回执 1', { exact: true }).waitFor();
  assert.ok(await confirm.isDisabled());
  await button(dialog, '取消').click();
  assert.equal((await get('modules/manage')).current.phase, 'INITIAL');
  await preview();
  await dialog.getByLabel('变更原因').fill('北区机房例行检修');
  await ack.check();
  await add('小会议室', 'meeting', b);
  await confirm.click();
  await button(dialog, '重新预检').click();
  await dialog.getByText('小会议室', { exact: true }).first().waitFor();
  assert.ok(!(await ack.isChecked()));
  const p = await preflight(ctx, 'mqtt', 'DISABLE');
  assert.deepEqual(p.counts, { NODE: 2, CONNECTION: 1, PROJECT: 2, GRANT: 2, TASK: 1 });
  assert.equal(p.waiting, 1);
  assert.equal(await dialog.locator('.mod-objects li').count(), p.items.length);
  assert.equal(
    await dialog.getByRole('link', { name: '北区接入' }).getAttribute('href'),
    url.slice(1),
  );
  assert.ok(!(await dialog.innerText()).includes(secret));
  await snap('preflight-' + driver);
  await page.setViewportSize({ width: 390, height: 844 });
  await snap('mobile-impact-' + driver);
  await fit();
  assert.ok(await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1));
  await ack.check();
  await confirm.click();
  const progress = page.getByLabel('最近变更');
  await progress.getByText(/待回执 1/).waitFor();
  await bookmark.getByText('此功能暂不可用').waitFor();
  assert.ok(bookmark.url().endsWith(url));
  await call('GET', 'node-mqtt', undefined, 404);
  await call(
    'POST',
    'node-actions/execute',
    { previewId: stale.previewId, confirmationId: randomUUID() },
    409,
  );
  await snap('draining-' + driver);
  assert.ok(await device.publish(feedback(accepted.op)));
  await accepted.wait((t) => t.status === 'SUCCESS');
  await progress.getByText('已停用').waitFor();
  assert.equal((await get('modules/changes/1')).token, '');
  assert.equal((await get('modules/changes/1')).waiting, 1);
  await button(page, '变更记录').click();
  await button(page, '影响清单').click();
  await dialog.getByText('北区接入', { exact: true }).waitFor();
  assert.equal(await dialog.getByRole('checkbox').count(), 0);
  await button(dialog, '关闭清单').click();
  await button(page, '模块列表').click();
  await fit();
  await page.setViewportSize({ width: 1460, height: 960 });
  await permission(ctx);
  await call('PATCH', 'credentials/' + key.id, { status: 'DISABLED' });
  await change(ctx, 'mqtt', 'ENABLE', 'FAILED');
  await button(page, '刷新数据').click();
  await progress.getByText('启用失败').waitFor();
  await progress.getByText(/凭据/).waitFor();
  await snap('failure-recovery-' + driver);
  await call('PATCH', 'credentials/' + key.id, { status: 'ACTIVE' });
  await button(page, '预检启用').click();
  await dialog.getByLabel('变更原因').fill('接入凭据已恢复');
  await ack.check();
  await button(dialog, '确认启用').click();
  await target.waitFor();
  await online(ctx);
  assert.equal((await get('node-mqtt'))[0].id, endpoint.id);
  assert.equal((await get('modules/manage')).history.length, 3);
  assert.equal((await accepted.get()).status, 'SUCCESS');
  await device.close();
  console.log(
    'PASS',
    driver,
    'admin-only impact, two projects, invalidation, responsive confirmation, live drain, tabs, failed probe, recovery and original links',
  );
  await button(bookmark, '展开 AI 助手').waitFor();
  await change(ctx, 'ai', 'DISABLE', 'DISABLED');
  await button(page, '刷新数据').click();
  await button(bookmark, '展开 AI 助手').waitFor({ state: 'detached' });
  await bookmark.goto('/#/ai');
  await bookmark.getByText('此功能暂不可用').waitFor();
  await change(ctx, 'ai', 'ENABLE', 'ENABLED');
  await button(page, '刷新数据').click();
  await button(bookmark, '收起 AI 助手').click();
  await button(bookmark, '展开 AI 助手').waitFor();
  await bookmark.goto('/#/approvals');
  await bookmark.locator('a[href="#/approvals"]').first().waitFor();
  const catalog = base + '/draft/templates/catalog';
  assert.ok((await get(catalog)).length > 0);
  await change(ctx, 'delivery', 'DISABLE', 'DISABLED');
  await button(page, '刷新数据').click();
  await bookmark.getByText('此功能暂不可用').waitFor();
  assert.equal(await bookmark.locator('a[href="#/approvals"]').count(), 0);
  assert.equal((await get(catalog)).length, 0);
  await call(
    'POST',
    base + '/draft/templates/preview',
    { expectedRevision: 1, templateId: 'BUILD_ONLY', parameters: {} },
    409,
  );
  await button(bookmark, '全局资源搜索').click();
  const search = bookmark.getByLabel('资源类型', { exact: true });
  assert.doesNotMatch(await search.innerText(), /产物定义|产物版本/);
  assert.match(await search.innerText(), /节点组/);
  await change(ctx, 'delivery', 'ENABLE', 'ENABLED');
  await button(page, '刷新数据').click();
  await bookmark.locator('a[href="#/approvals"]').first().waitFor();
  assert.ok((await get(catalog)).length > 0);
  await button(bookmark, '全局资源搜索').click();
  assert.match(await search.innerText(), /产物定义/);
  await bookmark.close();
  console.log(
    'PASS',
    driver,
    'AI, navigation, direct access, global search and templates track current plan',
  );
}
async function run(driver) {
  await fixture(driver, async ({ root, bin, env }) =>
    lab(root, {}, async (station) => {
      await withNodeSession(bin, { ...env, ...station.trust }, (ctx) =>
        verify(ctx, station, driver),
      );
    }),
  );
}
(async () => {
  for (const driver of process.argv.length > 2 ? process.argv.slice(2) : ['sqlite', 'postgres'])
    await run(driver);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
