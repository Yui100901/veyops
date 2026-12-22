const assert = require('node:assert/strict');
const { withNodeApp } = require('../node-management/host.cjs');
const { withSSH } = require('../node-management/fixtures.cjs');
const { eventually } = require('./fixture.cjs');

withNodeApp(async ({ page, post, get, fit, snap }) =>
  withSSH(post, async (ssh) => {
    const ids = [];
    for (let i = 11; i >= 1; i--) {
      const server = await post('servers', {
        name: '应用服务器 ' + String(i).padStart(2, '0'),
        host: '127.0.0.1',
        port: ssh.port,
        username: 'deploy' + i,
        credentialId: ssh.credential.id,
        hostKeyFingerprint: ssh.fingerprint,
      });
      ids.push(server.id);
    }
    const group = await post('node-groups', { name: '分批验证', nodeIds: ids });
    const button = (name) => page.getByRole('button', { name, exact: true });
    await page.goto('/#/nodes?groupId=' + group.id);
    await button('整组控制').click();
    const dlg = page.getByRole('dialog');
    await dlg.getByLabel('命令', { exact: true }).fill('printf ssh-batch-check');
    await dlg.getByLabel('执行方式').selectOption('batched');
    await dlg.getByLabel('每批数量').fill('5');
    await dlg.getByLabel('最大并发').fill('2');
    await button('预览执行范围').click();
    const gates = dlg.getByRole('region', { name: '批次放行' });
    await gates.getByText('首台验证', { exact: false }).waitFor();
    assert.equal(await gates.locator('li').count(), 3);
    const sent = () => ssh.dispatched.filter((x) => x.includes('ssh-batch-check')).length;
    assert.equal(sent(), 0);
    await button('确认执行 11 个节点').click();
    await page.waitForURL(/#\/tasks\/[^?]+/);
    const id = new URL(page.url()).hash.slice(8).split('?')[0];
    const detail = await eventually(async () => {
      const value = await get('tasks/' + id);
      return value.finishedAt && value;
    }, 30000);
    assert.equal(detail.type, 'COMMAND');
    assert.equal(detail.status, 'SUCCESS');
    assert.deepEqual(
      detail.nodeBatches.map((b) => [b.size, b.successful, b.status]),
      [
        [1, 1, 'PASSED'],
        [5, 5, 'PASSED'],
        [5, 5, 'PASSED'],
      ],
    );
    assert.deepEqual(
      (await get('tasks/' + id + '/targets')).map((t) => t.serverId),
      ids,
    );
    assert.equal(sent(), 11);
    await page
      .getByText(/已通过 · 成功 5\/5/)
      .first()
      .waitFor();
    await page.getByText('1 · 应用服务器 11', { exact: true }).waitFor();
    await snap('details');
    await page.setViewportSize({ width: 390, height: 845 });
    await fit();
    console.log(
      'PASS ordered 11 SSH targets, canary, 2 groups of 5, one delivery per account and task details',
    );
  }),
).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
