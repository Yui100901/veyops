const assert = require('node:assert/strict');
const { withNodeApp } = require('../node-management/host.cjs');
const { graph, publish } = require('./flow-fixture.cjs');

withNodeApp(async (ctx) => {
  const { page, post, get, call, fit, snap } = ctx;
  const project = await post('projects', { name: '入口来源验证', slug: 'entry-test' });
  const base = 'projects/' + project.id + '/execution-graph';
  const url = '/#/' + base;
  const definition = graph(
    [
      [
        'auto',
        'START',
        '机房联动',
        {
          start: {
            allowedSources: ['RESOURCE_EVENT'],
            parameters: [{ key: 'MODE', kind: 'TEXT', defaultValue: 'test' }],
          },
        },
      ],
      ['decision', 'CONDITION', '运行模式', { condition: { parameterKey: 'MODE', value: 'test' } }],
      ['yes', 'LOG', '测试分支', { message: 'test' }],
      ['no', 'LOG', '正常分支', { message: 'normal' }],
      ['done', 'END', '结束'],
      ['other', 'START', '手动自检'],
      ['log', 'LOG', '记录', { message: 'manual' }],
      ['end', 'END', '自检结束'],
    ],
    [
      ['auto', 'decision'],
      ['decision', 'yes', 'TRUE'],
      ['decision', 'no', 'FALSE'],
      ['yes', 'done'],
      ['no', 'done'],
      ['other', 'log'],
      ['log', 'end'],
    ],
    [
      ['auto', 'done'],
      ['other', 'end'],
    ],
  );
  await publish(ctx, base, definition);
  await call(
    'POST',
    base + '/flows/auto/run-defaults',
    { version: 1, idempotencyKey: 'deny' },
    403,
  );
  await page.goto(url + '?pane=draft&node=auto');
  const sources = page.locator('[data-graph-node-field="start.allowedSources"]').first();
  await sources.locator('summary').click();
  const manual = sources.getByRole('checkbox', { name: '手动运行' });
  assert.equal(await manual.isChecked(), false);
  await sources.getByRole('button', { name: '仅上游关联' }).click();
  assert.equal(await manual.isChecked(), false);
  assert.equal(await sources.getByRole('checkbox', { name: '上游执行链' }).isChecked(), true);
  await sources.getByRole('button', { name: '仅资源事件' }).click();
  await snap('policy');
  await page.goto('/#/projects');
  await page.reload();
  const card = page.locator('.project-flow-list li').filter({ hasText: '机房联动' }).first();
  const link = card.getByRole('link', { name: /已禁手动/ });
  await card.waitFor({ state: 'attached' });
  await card.evaluate((el) => {
    const details = el.closest('details');
    if (details) details.open = true;
  });
  await link.click();
  const sim = page.getByRole('region', { name: '模拟执行链' });
  await sim.getByText('无副作用模拟').click();
  assert.equal(await page.locator('.graph-run-form').count(), 0);
  await sim.getByRole('button', { name: '模拟分支' }).click();
  const result = sim.getByRole('list', { name: '模拟路径' });
  await result.getByText(/TRUE/).waitFor();
  await sim.getByLabel('MODE', { exact: true }).fill('normal');
  await sim.getByRole('button', { name: '模拟分支' }).click();
  await result.getByText(/FALSE/).waitFor();
  await sim.getByText('自定义测试数据').click();
  await sim
    .getByLabel('测试输入 JSON')
    .fill(JSON.stringify({ inputs: { parameters: { 'input:MODE': 'normal' } } }));
  await sim.getByRole('button', { name: '模拟分支' }).click();
  await result.getByText(/FALSE/).waitFor();
  await sim.getByRole('button', { name: '恢复表单值' }).click();
  await sim.getByText('自定义测试数据').click();
  await sim.getByRole('button', { name: '模拟分支' }).click();
  await result.getByText(/FALSE/).waitFor();
  assert.equal(await page.getByText('填写运行参数', { exact: true }).count(), 0);
  assert.equal((await get(base + '/runs')).length, 0);
  await snap('simulation');
  await page.setViewportSize({ width: 390, height: 845 });
  await fit();
  await page.goto(url + '?pane=run&start=other');
  const form = page.locator('.graph-run-form');
  await form.getByRole('button', { name: '预览运行' }).click();
  await form.getByRole('button', { name: '确认启动' }).click();
  await page.waitForURL(/[?&]run=[a-f0-9-]+/);
  assert.equal((await get(base + '/runs')).length, 1);
  console.log(
    'PASS independent manual policy, project entry, presets, simulated decisions, no writes and unaffected legacy entry',
  );
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
