const assert = require('node:assert/strict');
const { withNodeApp } = require('../node-management/host.cjs');
const { graph, publish } = require('./flow-fixture.cjs');
const { eventually } = require('./fixture.cjs');

async function test(ctx) {
  const { page, post, get, fit, snap } = ctx;
  const project = await post('projects', { name: '平台执行', slug: 'platform-flow' });
  const base = 'projects/' + project.id + '/execution-graph';
  const url = '/#/' + base;
  const definition = graph(
    [
      ['start', 'START', '平台入口', { start: { execution: {}, artifacts: [] } }],
      ['log', 'LOG', '写入回执', { message: '已收到状态' }],
      ['end', 'END', '结束', { finish: { artifacts: [] } }],
      ['build', 'START', '构建入口'],
      ['compile', 'BUILD', '编译', { build: { buildCommand: 'true' } }],
      ['built', 'END', '构建结束'],
    ],
    [
      ['start', 'log'],
      ['log', 'end'],
      ['build', 'compile'],
      ['compile', 'built'],
    ],
    [
      ['start', 'end'],
      ['build', 'built'],
    ],
  );
  await publish(ctx, base, definition);
  await page.goto(url + '?pane=draft&node=start');
  await page
    .getByText(/平台运行 · 加入命令/)
    .first()
    .waitFor();
  assert.equal(await page.locator('[data-graph-node-field="start.execution.serverId"]').count(), 0);
  await page.getByText('更多节点', { exact: true }).first().click();
  await page.getByRole('button', { name: '记录日志', exact: true }).first().waitFor();
  await fit();
  await snap('draft');
  await page.goto(url + '?start=start');
  const form = page.locator('.graph-run-form');
  const button = (name) => form.getByRole('button', { name, exact: true });
  await button('预览运行').waitFor();
  assert.equal(await form.locator('.graph-run-target-picker').count(), 0);
  await button('预览运行').click();
  await form.getByText('执行位置 · 平台', { exact: true }).waitFor();
  await fit();
  await snap('preview');
  const response = page.waitForResponse((r) => r.url().endsWith('/flows/start/run'));
  await button('确认启动').click();
  const result = await response;
  assert.equal(result.status(), 201);
  const { data: run } = await result.json();
  assert.equal(run.status, 'SUCCESS');
  assert.equal(run.simplified.location, 'PLATFORM');
  assert.equal(run.simplified.workspacePath, undefined);
  assert.equal(run.nodes.find((n) => n.nodeId === 'log').log, '已收到状态');
  await eventually(async () => (await get(base + '/runs/' + run.id)).status === 'SUCCESS');
  await page.getByText('运行上下文', { exact: true }).click();
  await page.getByText('执行位置 · 平台', { exact: true }).first().waitFor();
  await fit();
  await snap('run');
  await page.goto(url + '?start=build');
  await form.locator('.graph-run-target-picker').waitFor();
  assert(await button('预览运行').isDisabled());
  console.log('platform editor, preview, run, history and isolated remote entry passed');
}
withNodeApp(test).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
