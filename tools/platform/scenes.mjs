import assert from 'node:assert/strict';
import { withGateway } from '../node-management/gateway-fixture.cjs';
import { powerRoom } from '../node-management/action-fixture.cjs';
import { graph, publish } from './flow-fixture.cjs';
import { authorize } from './flow-grants.cjs';
import { eventually } from './fixture.cjs';

await withGateway(async (ctx, peer) => {
  const { post, get, page, fit, snap } = ctx;
  const p = await post('projects', {
    slug: 'rooms',
    name: '会议室',
    workspace: { flows: true, delivery: false },
  });
  const { a, b } = await powerRoom(ctx, peer);
  const path = 'projects/' + p.id;
  const calls = [];
  peer.respond = (op) => {
    calls.push(op);
    return { status: 'SUCCESS' };
  };
  const permits = [];
  for (const node of [a, b]) {
    permits.push(
      await authorize(ctx, p.id, {
        ref: { kind: 'NODE', module: 'nodes', id: node.id },
        purpose: 'CONTROL',
        capability: { id: 'power.set', version: 1 },
        parameters: { on: [true] },
      }),
    );
  }
  const button = (name, root = page) => root.getByRole('button', { name, exact: true });
  const dialog = page.getByRole('dialog');
  await page.goto('/#/' + path + '/scenes');
  await button('添加角色').click();
  await dialog.getByLabel('角色标识').fill('lighting');
  await dialog.getByLabel('角色名称').fill('灯具');
  await dialog.getByLabel('能力及版本').selectOption('power.set@1');
  await dialog.getByLabel('手动控制').check();
  await button('应用到草稿', dialog).click();
  await button('添加实例').click();
  await dialog.getByLabel('实例标识').fill('101');
  await dialog.getByLabel('实例名称').fill('会议室 101');
  await dialog.getByLabel('灯具授权').selectOption(permits[0].id);
  await button('应用到草稿', dialog).click();
  await button('预览影响').click();
  await dialog.getByText(/影响 1 个实例/).waitFor();
  await button('确认保存场景', dialog).click();
  await page.getByText('配置已保存 · 1 个角色 · 1 个实例', { exact: true }).waitFor();
  await button('批量配置').click();
  const raw = dialog.getByLabel('角色与实例 JSON');
  const spec = JSON.parse(await raw.inputValue());
  spec.instances.push({
    ...spec.instances[0],
    id: '102',
    name: '会议室 102',
    bindings: { lighting: { nodeId: b.id, grantIds: [permits[1].id] } },
  });
  await raw.fill(JSON.stringify(spec));
  await button('预览批量影响', dialog).click();
  await button('确认保存场景', dialog).click();
  await page.getByText('配置已保存 · 1 个角色 · 2 个实例', { exact: true }).waitFor();
  await fit();
  await snap('scenes');
  const cfg = {
    roleId: 'lighting',
    capability: { key: 'power.set', version: 1 },
    parameters: { on: true },
    timeoutSeconds: 60,
  };
  const def = graph(
    [
      ['start', 'START', '照明'],
      ['lamp', 'RESOURCE_ACTION', '打开灯光', { resourceAction: cfg }],
      ['end', 'END', '结束'],
    ],
    [
      ['start', 'lamp'],
      ['lamp', 'end'],
    ],
  );
  const base = path + '/execution-graph';
  await publish(ctx, base, def);
  await page.goto('/#/' + base + '?pane=draft&node=lamp');
  const editor = page.locator('[data-graph-node-field="resourceAction"]');
  await editor.getByText(/由场景实例提供/).waitFor();
  assert.equal(await editor.getByLabel('已授权资源与能力').inputValue(), 'role:lighting');
  await page.goto('/#/' + base + '?start=start');
  const form = page.locator('.graph-run-form');
  await form.getByLabel('场景实例').selectOption('102');
  await button('预览运行', form).click();
  await form.getByText('场景实例 · 会议室 102', { exact: true }).waitFor();
  await fit();
  await snap('selected');
  const res = page.waitForResponse((r) => r.url().endsWith('/flows/start/run'));
  await button('确认启动', form).click();
  const run = (await (await res).json()).data;
  const done = await eventually(async () => {
    const v = await get(base + '/runs/' + run.id);
    return v.status === 'SUCCESS' && v;
  });
  assert.equal(done.simplified.scene.id, '102');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].nodeId, b.id);
  console.log(
    'PASS role editor, batch configuration, grant selection, instance preview and actual TLS dispatch',
  );
});
