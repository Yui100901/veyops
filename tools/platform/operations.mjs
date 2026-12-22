import assert from 'node:assert/strict';
import { withNodeApp } from '../node-management/host.cjs';
import { graph, publish } from './flow-fixture.cjs';
import { eventually } from './fixture.cjs';

await withNodeApp(async (ctx) => {
  const { page, post, get, call, snap, fit } = ctx;
  const p = await post('projects', {
    name: '楼宇控制',
    slug: 'building',
    workspace: { flows: true, delivery: false },
  });
  const project = 'projects/' + p.id;
  const base = project + '/execution-graph';
  const url = '/#/' + project + '/operations';
  const path = project + '/workspace/operations';
  const param = {
    key: 'MODE',
    label: '会议类型',
    kind: 'SELECT',
    required: true,
    options: ['普通', '视频'],
  };
  const read = (from, key, nodeId) => ({
    as: 'mode',
    from,
    key,
    nodeId,
    type: 'TEXT',
    onMissing: 'FAIL',
  });
  const def = graph(
    [
      [
        'start',
        'START',
        '进入会议',
        { start: { parameters: [param], allowedSources: ['MANUAL', 'FLOW_CALL'] } },
      ],
      ['log', 'LOG', '准备设备', { message: '会议就绪' }],
      ['end', 'END', '结果', { reads: [read('PARAMETER', 'MODE')] }],
    ],
    [
      ['start', 'log'],
      ['log', 'end'],
    ],
  );
  await publish(ctx, base, def);
  const dialog = page.getByRole('dialog');
  const button = (name, root = page) => root.getByRole('button', { name, exact: true });
  await page.goto(url);
  await button('新建项目操作').click();
  await dialog.getByLabel('操作名称').fill('会议模式');
  await dialog.getByLabel('说明').fill('选择会议类型，启动投屏和照明流程。');
  await dialog.getByLabel('已发布入口').selectOption('start');
  await dialog.getByLabel('手动调用').check();
  await dialog.getByLabel('图内调用').check();
  await dialog.getByLabel('调用入口 ID').fill('lobby');
  await button('核对操作定义', dialog).click();
  await button('保存项目操作', dialog).waitFor();
  await snap('edit');
  await button('保存项目操作', dialog).click();
  const row = page.locator('.operation-item').filter({ hasText: '会议模式' });
  await row.waitFor();
  const [op] = await get(path);
  assert.equal(op.version, 1);
  assert.equal(op.canRun, true);
  await call(
    'POST',
    path + '/' + op.id + '/preview',
    { revision: 1, parameters: { MODE: 'bad' } },
    400,
  );
  await call(
    'POST',
    path + '/' + op.id + '/preview',
    { revision: 1, triggerType: 'FLOW_CALL', parameters: { MODE: '普通' } },
    400,
  );
  await page.setViewportSize({ width: 390, height: 844 });
  await fit();
  await snap('mobile');
  await button('预览并调用', row).click();
  await dialog.getByLabel(/会议类型/).selectOption({ label: '普通' });
  await button('预览调用', dialog).click();
  await button('确认调用', dialog).waitFor();
  await fit();
  await snap('preview');
  const result = page.waitForResponse((r) => r.url().endsWith('/operations/' + op.id + '/run'));
  await button('确认调用', dialog).click();
  const run = (await (await result).json()).data;
  assert.equal(run.status, 'SUCCESS');
  assert.equal(run.outputs.mode, '普通');
  await page.waitForURL('**/execution-graph?**run=' + run.id + '**');
  await page.setViewportSize({ width: 1460, height: 960 });
  await page
    .getByText(/项目操作 · 会议模式/)
    .first()
    .waitFor();
  const definition = graph(
    [
      ['lobby', 'START', '访客预约'],
      [
        'call',
        'FLOW_CALL',
        '运行会议模式',
        {
          stepVersion: 2,
          operationCall: {
            operationId: op.id,
            revision: 1,
            parameters: { MODE: '视频' },
            outputs: op.outputs,
          },
        },
      ],
      ['finish', 'END', '完成', { reads: [read('STEP', 'mode', 'call')] }],
    ],
    [
      ['lobby', 'call'],
      ['call', 'finish'],
    ],
    [['lobby', 'finish']],
  );
  await publish(ctx, base, definition);
  await page.goto('/#/' + base + '?pane=draft&node=call');
  await page.reload();
  const editor = page.getByLabel('调用项目操作');
  await editor.waitFor();
  assert.equal(await editor.inputValue(), op.id);
  await fit();
  await snap('canvas');
  await page.goto('/#/' + base + '?start=lobby');
  const form = page.locator('.graph-run-form');
  await button('预览运行', form).click();
  await form.getByText(/会议模式 · v1 · 修订 1/).waitFor();
  const response = page.waitForResponse((r) => r.url().endsWith('/flows/lobby/run'));
  await button('确认启动', form).click();
  const parent = (await (await response).json()).data;
  const child = parent.nodes.find((n) => n.nodeId === 'call').childRunId;
  assert.ok(child);
  const done = await eventually(async () => {
    const r = await get(base + '/runs/' + parent.id);
    return r.status === 'SUCCESS' && r;
  });
  assert.equal(done.outputs.mode, '视频');
  const actual = await get(base + '/runs/' + child);
  assert.equal(actual.version, 1);
  assert.equal(actual.parentRunId, parent.id);
  await page.goto('/#/' + base + '?pane=history&run=' + parent.id + '&node=call');
  await page.getByText('查看子流运行', { exact: true }).first().click();
  await page.getByText('返回父运行', { exact: true }).first().waitFor();
  assert.ok(page.url().includes(child));
  await snap('receipt');
  await page.goto(url);
  await button('停用', row).click();
  await button('停用', dialog).click();
  await row.getByText('已停用', { exact: true }).waitFor();
  assert.equal(await button('预览并调用', row).count(), 0);
  console.log(
    'PASS operation editor, mobile preview, manual dispatch, typed result, locked child version, bidirectional links and disable',
  );
});
