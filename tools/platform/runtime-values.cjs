const assert = require('node:assert/strict');
const { withNodeApp } = require('../node-management/host.cjs');
const { graph, publish } = require('./flow-fixture.cjs');
const binding = (as, onMissing) => ({
  as,
  onMissing,
  from: 'STEP',
  key: 'value',
  type: 'NUMBER',
  nodeId: 'sample',
});
async function test(ctx) {
  const { page, post, fit, snap } = ctx;
  const project = await post('projects', { name: '温度试验', slug: 'thermometer' });
  const base = 'projects/' + project.id + '/execution-graph';
  const url = '/#/' + base;
  const definition = graph(
    [
      [
        'start',
        'START',
        '温度检查',
        { start: { parameters: [{ key: 'CELSIUS', kind: 'NUMBER', label: '当前温度' }] } },
      ],
      [
        'sample',
        'FUNCTION',
        '温度来源',
        {
          operation: 'NUMBER_VALUE',
          stepVersion: 1,
          reads: [
            { as: 'value', from: 'PARAMETER', key: 'CELSIUS', type: 'NUMBER', onMissing: 'OMIT' },
          ],
        },
      ],
      [
        'decide',
        'CONDITION',
        '判断温度',
        {
          reads: [binding('value', 'ROUTE')],
          branch: {
            cases: [
              { id: 'hot', op: 'GT', value: '30', label: '高温' },
              { id: 'absent', op: 'QUALITY', value: 'MISSING', label: '缺测' },
            ],
          },
        },
      ],
      ['hot', 'LOG', '过热', { message: '高温', reads: [binding('degrees', 'FAIL')] }],
      ['lost', 'LOG', '缺测', { message: '检查设备' }],
      ['normal', 'LOG', '正常', { message: '正常' }],
      ['end', 'END', '结果', { reads: [binding('degrees', 'OMIT')] }],
    ],
    [
      ['start', 'sample'],
      ['sample', 'decide'],
      ['decide', 'hot', 'CASE:hot'],
      ['decide', 'lost', 'CASE:absent'],
      ['decide', 'normal', 'DEFAULT'],
      ['hot', 'end'],
      ['lost', 'end'],
      ['normal', 'end'],
    ],
  );
  await publish(ctx, base, definition);
  await page.goto(url + '?pane=draft&node=decide');
  await page.getByText('运行时判断', { exact: true }).first().waitFor();
  const picker = page.locator('[data-graph-node-field="reads"]');
  assert.match(await picker.innerText(), /温度来源.*数值/s);
  await page.getByText('比较方式', { exact: true }).first().waitFor();
  await fit();
  await snap('fields');
  const form = page.locator('.graph-run-form');
  const button = (name) => form.getByRole('button', { name, exact: true });
  for (const [value, path] of [
    [32.5, 'CASE:hot'],
    [26, 'DEFAULT'],
    [undefined, 'CASE:absent'],
  ]) {
    await page.goto(url + '?start=start');
    const input = form.getByLabel('当前温度', { exact: true });
    await input.waitFor();
    await input.fill(value === undefined ? '' : String(value));
    await button('预览运行').click();
    await form.getByText('运行时求值', { exact: true }).waitFor();
    await fit();
    if (value === 32.5) await snap('pending');
    const response = page.waitForResponse((r) => r.url().endsWith('/flows/start/run'));
    await button('确认启动').click();
    const result = await response;
    assert.equal(result.status(), 201);
    const { data } = await result.json();
    assert.equal(data.status, 'SUCCESS');
    assert.equal(data.outputs.degrees, value);
    const decision = data.nodes.find((n) => n.nodeId === 'decide');
    assert.equal(decision.output.branchId, path);
    assert.equal(decision.readEvidence.value.quality, value === undefined ? 'MISSING' : 'GOOD');
    await page.getByText('运行时取值 · 出口 ' + path, { exact: true }).waitFor();
    await fit();
    if (!value) await snap('missing');
  }
  console.log(
    'typed reference picker, pending branch, hot/normal/missing, history and outputs passed',
  );
}
withNodeApp(test).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
