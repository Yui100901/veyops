const assert = require('node:assert/strict');
const { setTimeout: delay } = require('node:timers/promises');
const { withGateway } = require('../node-management/gateway-fixture.cjs');
const { powerRoom } = require('../node-management/action-fixture.cjs');

withGateway(async (ctx, peer) => {
  const { page, post, fit, snap } = ctx;
  const { a, b, link, device, waitTask } = await powerRoom(ctx, peer);
  const ids = [a.id, b.id];
  while (ids.length < 11) {
    const m = await device('plug', '灯 ' + (ids.length + 1));
    await link(m, 'unit-' + ids.length);
    ids.push(m.id);
  }
  const group = await post('node-groups', { name: '走廊照明', nodeIds: ids });
  let active = 0,
    peak = 0;
  const completed = new Set();
  let outOfOrder = false;
  peer.respond = async (msg) => {
    const i = ids.indexOf(msg.nodeId);
    if (
      i < 0 ||
      (i >= 1 && !completed.has(0)) ||
      (i >= 6 && [1, 2, 3, 4, 5].some((t) => !completed.has(t)))
    )
      outOfOrder = true;
    peak = Math.max(peak, ++active);
    await delay(160);
    active--;
    completed.add(i);
    return { status: i === 3 ? 'FAILED' : 'SUCCESS' };
  };
  const button = (name) => page.getByRole('button', { name, exact: true });
  await page.goto('/#/nodes?groupId=' + group.id);
  await button('整组控制').click();
  const dlg = page.getByRole('dialog');
  await dlg.getByLabel('通电', { exact: true }).selectOption('true');
  await dlg.getByLabel('执行方式').selectOption('batched');
  await dlg.getByLabel('每批数量').fill('5');
  await dlg.getByLabel('最大并发').fill('2');
  await dlg.getByLabel(/放行成功率/).fill('80');
  await button('预览执行范围').click();
  const gates = dlg.getByRole('region', { name: '批次放行' });
  await gates.getByText('首台验证', { exact: false }).waitFor();
  assert.equal(await gates.locator('li').count(), 3);
  assert.equal(peer.actions.length, 0);
  await snap('preview');
  await button('确认执行 11 个节点').click();
  await page.waitForURL(/#\/tasks\/[^?]+/);
  const id = new URL(page.url()).hash.slice(8).split('?')[0];
  const detail = await waitTask(id, (t) => t.status === 'PARTIAL_FAILED');
  assert.equal(outOfOrder, false);
  assert.equal(peak, 2);
  assert.equal(peer.actions.length, 11);
  assert.equal(completed.size, 11);
  assert.deepEqual(
    detail.nodeBatches.map((v) => [v.size, v.successful, v.status]),
    [
      [1, 1, 'PASSED'],
      [5, 4, 'PASSED'],
      [5, 5, 'PASSED'],
    ],
  );
  await page.getByText(/已通过 · 成功 4\/5/).waitFor();
  await page.setViewportSize({ width: 390, height: 845 });
  await fit();
  await snap('detail');
  console.log(
    '11 TLS devices, canary, 4/5 at 80%, peak concurrency 2, no overlap, immutable batch decisions and task detail passed',
  );
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
