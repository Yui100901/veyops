const assert = require('node:assert/strict');
const { withGateway } = require('../node-management/gateway-fixture.cjs');
const { powerRoom } = require('../node-management/action-fixture.cjs');
const { graph, publish } = require('./flow-fixture.cjs');
const { authorize } = require('./flow-grants.cjs');
const { eventually } = require('./fixture.cjs');

withGateway(async (ctx, peer) => {
  const { page, get, post, fit, snap } = ctx;
  const p = await post('projects', { name: '照明调度', slug: 'light-flow' });
  const { a, rack } = await powerRoom(ctx, peer);
  peer.respond = () => ({ status: 'SUCCESS' });
  const base = 'projects/' + p.id + '/execution-graph',
    url = '/#/' + base;
  async function action(kind, id) {
    const grant = await authorize(ctx, p.id, {
      ref: { kind, id, module: 'nodes' },
      purpose: 'CONTROL',
      capability: { id: 'power.set', version: 1 },
      parameters: { on: [true] },
    });
    const group = kind === 'NODE_GROUP';
    return {
      stepVersion: 1,
      resourceAction: {
        grantId: grant.id,
        capability: { key: 'power.set', version: 1 },
        target: group ? { groupId: id } : { nodeId: id },
        parameters: { on: true },
        timeoutSeconds: 60,
        policy: group
          ? {
              strategy: 'BATCHED',
              maxParallel: 2,
              failurePolicy: 'STOP',
              canary: true,
              batchSize: 2,
              successPercent: 100,
            }
          : undefined,
      },
    };
  }
  const definition = graph(
    [
      ['start', 'START', '照明入口'],
      ['one', 'RESOURCE_ACTION', '打开单灯', await action('NODE', a.id)],
      ['room', 'RESOURCE_ACTION', '点亮机房', await action('NODE_GROUP', rack.id)],
      ['end', 'END', '结束'],
    ],
    [
      ['start', 'one'],
      ['one', 'room'],
      ['room', 'end'],
    ],
  );
  await publish(ctx, base, definition);
  await page.goto(url + '?pane=draft&node=room');
  const editor = page.locator('[data-graph-node-field="resourceAction"]');
  await editor.getByLabel('群控策略').waitFor();
  assert.equal(await editor.getByLabel('群控策略').inputValue(), 'BATCHED');
  await editor.getByLabel('操作范围').selectOption('dynamic');
  await editor.getByPlaceholder('多个标签用逗号分隔').fill('一层,大厅');
  await editor.getByLabel('操作范围').selectOption('group');
  await fit();
  await snap('grants');
  await page.goto(url + '?start=start');
  await page.getByRole('button', { name: '保存并离开', exact: true }).click();
  const form = page.locator('.graph-run-form');
  await form.getByRole('button', { name: '预览运行', exact: true }).click();
  await form.getByText(/本次执行 2 个节点/).waitFor();
  await form.getByText('核对冻结的目标清单').last().click();
  await fit();
  await snap('preview');
  const response = page.waitForResponse((r) => r.url().endsWith('/flows/start/run'));
  await form.getByRole('button', { name: '确认启动' }).click();
  const result = await response;
  assert.equal(result.status(), 201);
  const { data: run } = await result.json();
  await eventually(async () => (await get(base + '/runs/' + run.id)).status === 'SUCCESS');
  const detail = await get(base + '/runs/' + run.id);
  const room = detail.nodes.find((v) => v.nodeId === 'room');
  assert.equal(room.output.success, 2);
  assert.equal(room.output.batches.length, 2);
  assert.equal(peer.actions.length, 3);
  assert(!JSON.stringify(detail).includes(peer.token));
  await page.goto(url + '?pane=history&run=' + run.id + '&node=room');
  const op = room.output.operations[1];
  await page.getByText(/逐台结果 · 成功 2/).waitFor();
  await fit();
  await snap('result');
  await page.getByRole('link', { name: new RegExp(op.operationId) }).click();
  const back = page.getByRole('link', { name: /返回发起步骤/ });
  await back.waitFor();
  await page.getByText(op.operationId, { exact: true }).waitFor();
  await fit();
  await snap('task');
  await back.click();
  await page.getByText(/逐台结果 · 成功 2/).waitFor();
  await page.setViewportSize({ width: 390, height: 844 });
  await fit();
  await snap('mobile');
  console.log(
    'PASS project grant, single and grouped flow actions, frozen preview, per-operation drilldown and return',
  );
}).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
