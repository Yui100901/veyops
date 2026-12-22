const assert = require('node:assert/strict');
const { withGateway } = require('./gateway-fixture.cjs');
const { powerRoom } = require('./action-fixture.cjs');
const { account, withSSH } = require('./fixtures.cjs');

async function actions(ctx, peer, ssh) {
  const { get, post, call, page, fit, snap } = ctx;
  const { a, b, s, rack, gateway, mapping, tokens, issue, waitTask, receipt } = await powerRoom(
    ctx,
    peer,
  );
  const button = (name) => page.getByRole('button', { name, exact: true });
  const dialog = page.getByRole('dialog');
  const action = dialog.getByLabel('执行动作', { exact: true });
  const check = () => button('预览执行范围').click();
  const confirm = (n) => button('确认执行 ' + n + ' 个节点');
  const dlgFit = async () =>
    assert.equal(
      await dialog.evaluate((d) =>
        [d, ...d.querySelectorAll('.form-body')].every(
          (el) => el.scrollWidth <= el.clientWidth + 1,
        ),
      ),
      true,
    );
  async function task() {
    await page.waitForURL(/#\/tasks\/[^?]+/);
    return new URL(page.url()).hash.slice(8).split('?')[0];
  }
  const server = await post('servers', {
    name: 'Web-01',
    host: '127.0.0.1',
    port: ssh.port,
    username: 'deploy',
    credentialId: ssh.credential.id,
    hostKeyFingerprint: ssh.fingerprint,
  });
  const mixed = await post('node-groups', {
    name: '一号机房',
    nodeIds: [server.id, a.id, b.id, s.id],
  });
  const timer = 'power.offAfter';
  await post('node-capabilities', {
    id: timer,
    name: '定时关闭',
    state: 'PUBLISHED',
    direction: 'ACTION',
    adapter: 'GATEWAY',
    permission: 'OPERATOR',
    batch: true,
    fields: [
      {
        key: 'minutes',
        label: '等待分钟',
        type: 'integer',
        required: true,
        min: 1,
        max: 60,
        unit: '分钟',
      },
    ],
  });
  await call('PATCH', 'node-gateways/' + gateway.id, {
    expectedRevision: gateway.revision,
    operations: [
      mapping,
      { id: timer, version: 1, operation: 'relay.timer', parameters: { minutes: 'delay' } },
    ],
  });
  for (const n of [a, b]) tokens[n.id] = await issue(n);
  async function addTimer(n, min, max) {
    const p = 'nodes/' + n.id;
    await call('PATCH', p, {
      expectedRevision: (await get(p)).revision,
      bindings: [{ id: timer, version: 1, limits: { minutes: { min, max } } }],
    });
    await issue(n, timer);
  }
  await addTimer(a, 1, 45);
  const node = (n) => '/#/nodes?nodeId=' + n.id;
  const group = (g) => '/#/nodes?groupId=' + g.id;
  const filtered = group(rack) + '&q=' + encodeURIComponent('插座 A');
  await page.goto(group(mixed) + '&q=Web-01');
  await page.getByText('当前显示 1 个 · 匹配 1 个 · 全组 4 个').waitFor();
  await page.getByText('混合组不能整组控制').waitFor();
  assert.equal(await button('整组控制').count(), 0);
  await page.goto(node(s));
  await page.getByText('仅提供数据上报').waitFor();
  assert.equal(await button('控制节点').count(), 0);
  await page.goto(node(a));
  await button('控制节点').press('Enter');
  assert.equal(await action.locator('option').count(), 2);
  await action.selectOption(timer + '@1');
  const minutes = dialog.getByLabel('等待分钟', { exact: true });
  await minutes.fill('46');
  await check();
  assert.equal(await minutes.evaluate((el) => el.validity.rangeOverflow), true);
  await minutes.fill('7');
  await check();
  await confirm(1).waitFor();
  await dialog.getByText('7 分钟').waitFor();
  await button('修改参数').press('Enter');
  assert.equal(await minutes.inputValue(), '7');
  await page.keyboard.press('Escape');
  assert.equal(peer.actions.length, 0);
  await page.goto(filtered);
  await page.getByText('当前显示 1 个 · 匹配 1 个 · 全组 2 个').waitFor();
  await button('整组控制').press('Enter');
  assert.deepEqual(await action.locator('option').allTextContents(), ['设置通断 · v1']);
  await dialog.getByLabel('通电', { exact: true }).selectOption('true');
  await check();
  await confirm(2).waitFor();
  assert.deepEqual(await dialog.locator('li strong').allTextContents(), ['插座 A', '插座 B']);
  await snap('439-preview');
  const groupPath = 'node-groups/' + rack.id;
  const changed = await call('PATCH', groupPath, {
    name: rack.name,
    expectedRevision: rack.revision,
    nodeIds: [b.id, a.id],
  });
  await confirm(2).click();
  await dialog.getByText(/目标成员或顺序发生变化/).waitFor();
  await button('重新核对').press('Enter');
  await confirm(2).waitFor();
  assert.deepEqual(await dialog.locator('li strong').allTextContents(), ['插座 B', '插座 A']);
  assert.equal(peer.actions.length, 0);
  assert.equal((await get('tasks')).length, 0);
  await page.keyboard.press('Escape');
  await addTimer(b, 10, 60);
  await page.reload();
  await button('整组控制').click();
  await action.selectOption(timer + '@1');
  assert.equal(await minutes.getAttribute('min'), '10');
  assert.equal(await minutes.getAttribute('max'), '45');
  console.log(
    'PASS keyboard, action availability, mixed filters, ordered full preview, stale confirmation, shared limits',
  );
  await action.selectOption('power.set@1');
  await dialog.getByLabel('通电', { exact: true }).selectOption('false');
  await dialog.getByLabel('执行方式').selectOption('sequential');
  await check();
  await confirm(2).waitFor();
  await page.setViewportSize({ width: 390, height: 844 });
  await dlgFit();
  await snap('439-narrow-preview');
  const submits = [];
  const queries = [];
  peer.respond = (op) => ({ status: op.nodeId === a.id ? 'SUCCESS' : 'FAILED' });
  await page.route('**/api/v1/node-actions/execute', async (route) => {
    submits.push(route.request().postDataJSON());
    const result = await route.fetch();
    assert.equal(result.status(), 201);
    await route.abort('failed');
  });
  page.on('request', (req) => {
    if (req.url().endsWith('/node-actions/confirmation')) queries.push(req.postDataJSON());
  });
  await confirm(2).evaluate((el) => {
    el.click();
    el.click();
  });
  await dialog.getByText(/未收到确认结果/).waitFor();
  assert.equal(submits.length, 1);
  await page.unroute('**/api/v1/node-actions/execute');
  await page.reload();
  await button('查询原结果').press('Enter');
  const original = await task();
  assert.deepEqual(queries, submits);
  await page.getByRole('heading', { name: '逐节点结果 · 2' }).waitFor();
  await page.getByRole('checkbox', { name: '重试 插座 B' }).waitFor();
  assert.equal(await page.getByRole('checkbox', { name: '重试 插座 A' }).count(), 0);
  assert.equal((await get('tasks')).length, 1);
  assert.deepEqual(
    peer.actions.map((x) => x.nodeId),
    [b.id, a.id],
  );
  assert.ok(peer.actions.every((x) => x.parameters.enabled === false));
  await fit();
  await snap('439-partial');
  await page.getByRole('link', { name: '返回节点组 · 机柜供电' }).click();
  await page.getByText('当前显示 1 个 · 匹配 1 个 · 全组 2 个').waitFor();
  await page.goBack();
  await page.getByRole('checkbox', { name: '重试 插座 B' }).check();
  await call('PATCH', groupPath, {
    expectedRevision: changed.revision,
    nodeIds: [b.id, s.id],
    name: '改名后的混合组',
  });
  await button('预览重试（1）').press('Enter');
  await confirm(1).waitFor();
  assert.deepEqual(await dialog.locator('li strong').allTextContents(), ['插座 B']);
  await dialog.getByText(/机柜供电 · 重试所选/).waitFor();
  peer.respond = () => ({ status: 'ACCEPTED' });
  await confirm(1).press('Enter');
  await page.waitForURL((url) => url.hash.startsWith('#/tasks/') && !url.hash.includes(original));
  const retry = await task();
  assert.equal((await get('tasks/' + retry)).sourceTaskId, original);
  await page.locator('article').getByText('等待回执').waitFor();
  assert.equal(peer.actions.length, 3);
  await receipt(peer.actions[2], 'SUCCESS');
  await page.locator('article').getByText('成功', { exact: true }).waitFor();
  await page.locator('article summary').click();
  await page.getByText(/已采纳/).waitFor();
  await page.getByRole('link', { name: '查看来源任务' }).click();
  await page.getByRole('link', { name: '查看重试任务' }).waitFor();
  assert.equal(await page.getByRole('checkbox', { name: /重试/ }).count(), 0);
  console.log(
    'PASS lost response, same confirmation lookup after reload, selected retry snapshot, async receipt and source links',
  );
  peer.respond = () => null;
  await page.goto(node(a));
  await button('控制节点').click();
  await action.selectOption('power.set@1');
  await dialog.getByLabel('通电', { exact: true }).selectOption('true');
  await check();
  await confirm(1).press('Enter');
  const unknown = await task();
  await button('核实结果').waitFor();
  await page.reload();
  await page.locator('article').getByText('待核实', { exact: true }).waitFor();
  assert.equal(await page.locator('article input[type=checkbox]').count(), 0);
  assert.ok(!(await page.locator('main').innerText()).includes(peer.token));
  await fit();
  await snap('439-unknown');
  for (const role of ['OPERATOR', 'VIEWER']) {
    const actor = await account(ctx, 'node-action-' + role.toLowerCase(), role);
    const p = actor.page;
    await p.goto('/#/tasks/' + unknown);
    await p.locator('article').getByText('待核实', { exact: true }).waitFor();
    assert.equal(await p.getByRole('button', { name: '核实结果' }).count(), 0);
    await p.goto(node(b));
    await p.getByText(/实例能力 · 2/).waitFor();
    assert.equal(
      await p.getByRole('button', { name: '控制节点' }).count(),
      role === 'OPERATOR' ? 1 : 0,
    );
    await actor.context.close();
  }
  await button('核实结果').click();
  await dialog.locator('[name=outcome]').selectOption('FAILED');
  await dialog.locator('[name=note]').fill('现场确认开关未动作');
  await button('记录核实结果').click();
  await page.getByRole('checkbox', { name: '重试 插座 A' }).waitFor();
  await page.getByText(/现场确认开关未动作/).waitFor();
  assert.equal((await get('tasks/' + unknown)).status, 'FAILED');
  assert.equal(peer.actions.length, 4);
  console.log(
    'PASS unknown requires admin resolution, no blind retry, viewer and operator permissions',
  );
  peer.respond = () => ({ status: 'ACCEPTED' });
  await page.goto(node(b));
  await button('控制节点').click();
  await action.selectOption('power.set@1');
  await dialog.getByLabel('通电', { exact: true }).selectOption('true');
  await check();
  await confirm(1).click();
  const cancelled = await task();
  await page.locator('article').getByText('等待回执', { exact: true }).waitFor();
  await button('取消任务').click();
  await button('确认取消').click();
  await waitTask(cancelled, (t) => t.status === 'NEEDS_ATTENTION');
  await button('核实结果').waitFor({ timeout: 16000 });
  assert.equal(peer.actions.length, 5);
  await page.goto('/#/tasks');
  await page.getByRole('link', { name: '插座 B · 设置通断', exact: true }).first().waitFor();
  await page.setViewportSize({ width: 1460, height: 960 });
  await page.goto(node(server));
  await button('控制节点').click();
  await dialog.getByLabel('命令', { exact: true }).fill('printf nodes-verified');
  await check();
  await confirm(1).click();
  const cmd = await task();
  const success = await waitTask(cmd, (t) => t.status === 'SUCCESS');
  assert.equal(success.type, 'COMMAND');
  assert.equal(success.nodeSource.id, server.id);
  assert.equal(ssh.dispatched.filter((x) => x.includes('nodes-verified')).length, 1);
  assert.equal(peer.actions.length, 5);
  await page.getByRole('link', { name: '返回节点 · Web-01' }).click();
  await button('控制节点').waitFor();
  assert.ok(page.url().endsWith(node(server)));
  console.log(
    'PASS cancel after dispatch, original task list, real SSH command and return to node',
  );
}
withGateway((ctx, peer) => withSSH(ctx.post, (ssh) => actions(ctx, peer, ssh))).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
