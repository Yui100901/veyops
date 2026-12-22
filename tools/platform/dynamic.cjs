const assert = require('node:assert/strict');
const { withGateway } = require('../node-management/gateway-fixture.cjs');
const { powerRoom } = require('../node-management/action-fixture.cjs');

withGateway(async (ctx, peer) => {
  const { page, fit, get, call, post, snap } = ctx;
  const { a, b, s, rack, waitTask } = await powerRoom(ctx, peer);
  const mixed = await post('node-groups', { name: '一号机房', nodeIds: [a.id, s.id] });
  const tag = async (n, tags) => {
    const path = 'nodes/' + n.id;
    return call('PATCH', path, { tags, expectedRevision: (await get(path)).revision });
  };
  await tag(a, ['东区', '一层']);
  await tag(b, ['东区']);
  const button = (name) => page.getByRole('button', { name, exact: true });
  await page.goto('/#/nodes');
  await page.getByRole('link', { name: '动态群控' }).click();
  await page.getByLabel('目标类型', { exact: true }).selectOption('plug');
  const scope = page.getByLabel('分组范围', { exact: true });
  assert.equal(
    await scope
      .locator('option[value="' + mixed.id + '"]')
      .evaluate((option) => option.disabled && option.matches(':disabled')),
    true,
  );
  await scope.selectOption(rack.id);
  await page.getByLabel('必须包含的标签', { exact: true }).fill('东区，一层');
  await button('配置动态动作').click();
  const dlg = page.getByRole('dialog');
  await dlg.getByLabel('执行动作', { exact: true }).selectOption('power.set@1');
  await dlg.getByLabel('通电', { exact: true }).selectOption('true');
  await button('预览执行范围').click();
  await button('确认执行 1 个节点').waitFor();
  assert.deepEqual(await dlg.locator('li strong').allTextContents(), ['插座 A']);
  await tag(b, ['东区', '一层']);
  await button('确认执行 1 个节点').click();
  await dlg.getByText(/目标成员或顺序发生变化/).waitFor();
  assert.equal(peer.actions.length, 0);
  await button('重新核对').click();
  await button('确认执行 2 个节点').waitFor();
  assert.deepEqual(await dlg.locator('li strong').allTextContents(), ['插座 A', '插座 B']);
  await snap('preview');
  await page.setViewportSize({ width: 390, height: 840 });
  await fit();
  peer.respond = () => ({ status: 'SUCCESS' });
  await button('确认执行 2 个节点').click();
  await page.waitForURL(/#\/tasks\/[^?]+/);
  const id = new URL(page.url()).hash.slice(8).split('?')[0];
  const result = await waitTask(id, (t) => t.status === 'SUCCESS');
  assert.equal(peer.actions.length, 2);
  assert.equal(result.nodeAction.source.dynamic.groupId, rack.id);
  await page
    .getByRole('link', { name: /返回动态群控/ })
    .first()
    .click();
  await page.getByLabel('目标类型', { exact: true }).waitFor();
  assert.equal(await scope.inputValue(), rack.id);
  await fit();
  await snap('filters');
  console.log(
    'Dynamic control, mixed-group exclusion, stale tag, reconfirm, TLS gateway, detail and mobile passed',
  );
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
