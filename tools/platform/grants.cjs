const assert = require('node:assert/strict');
const { withGateway } = require('../node-management/gateway-fixture.cjs');
const { account } = require('../node-management/fixtures.cjs');
const { powerRoom } = require('../node-management/action-fixture.cjs');
const { eventually } = require('./fixture.cjs');

withGateway(async (ctx, peer) => {
  const { page, get, call, post, fit } = ctx;
  const { a } = await powerRoom(ctx, peer);
  peer.respond = () => ({ status: 'SUCCESS' });
  const p = await post('projects', { name: '照明管理', slug: 'lighting' });
  const op = await account(ctx, 'light-operator', 'OPERATOR', true);
  const approval = await account(ctx, 'light-review', 'OPERATOR', true);
  const btn = (who, name) => who.getByRole('button', { name, exact: true });
  for (const u of [op, approval]) {
    const path = 'users/' + u.user.id + '/access';
    const scope = await get(path);
    await call('PUT', path, { ...scope, projectIds: [p.id] }, 200);
    assert.equal((await u.context.request.get('/api/v1/auth/me')).status(), 401);
    await u.login();
  }
  await page.goto('/#/settings/users');
  await btn(page, '项目授权').click();
  await page.getByLabel('授权项目').selectOption(p.id);
  await btn(page, '新增项目授权').click();
  await page.getByLabel('授权账号').selectOption(op.user.id);
  await page.getByLabel('授权用途').selectOption('CONTROL');
  await page.getByLabel('查找资源').fill(a.name);
  await btn(page, '选择').click();
  await page.getByLabel('是', { exact: true }).check();
  await page.getByLabel('独立审批人').selectOption(approval.user.id);
  await btn(page, '预览授权范围').click();
  await page.getByText(/独立审批通过后生效/).waitFor();
  await btn(page, '确认授予').click();
  await page.getByText(/待审批 · 修订 1/).waitFor();
  const base = 'projects/' + p.id + '/resources/grants';
  const [g] = await get(base);
  const path = '/api/v1/' + base + '/' + g.id;
  const input = {
    target: { nodeId: a.id },
    capability: { key: 'power.set', version: 1 },
    parameters: { on: true },
  };
  const deny = async (url, body) =>
    assert.equal((await op.context.request.post(url, { data: body })).status(), 403, url);
  await deny(path + '/approve', { expectedRevision: 1 });
  await deny(path + '/actions/preview', input);
  await deny('/api/v1/node-actions/preview', input);
  await approval.page.goto('/#/approvals');
  await btn(approval.page, '审批授权').click();
  await btn(approval.page, '确认').click();
  await approval.page.getByText(/已生效 · 修订 2/).waitFor();
  await deny(path + '/actions/preview', { ...input, parameters: { on: false } });
  await op.page.goto('/#/approvals');
  await btn(op.page, '预览授权动作').click();
  await btn(op.page, '确认').click();
  await eventually(() => peer.actions.length === 1);
  assert.equal(peer.actions[0].parameters.enabled, true);
  await op.page.getByText(/插座 A · SUCCESS/).waitFor({ timeout: 12000 });
  await page.reload();
  await btn(page, '项目授权').click();
  await btn(page, '撤销').click();
  await btn(page, '确认').click();
  await page.getByText(/已撤销 · 修订 3/).waitFor();
  await deny(path + '/actions/preview', input);
  await page.setViewportSize({ width: 390, height: 860 });
  await fit();
  await op.page.reload();
  await op.page.getByText('本项目暂无授权记录。').waitFor();
  assert.equal(peer.actions.length, 1);
  await op.context.close();
  await approval.context.close();
  console.log(
    'PASS scoped user grant, independent approval, server-side denials, authorized action, task status and revocation',
  );
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
