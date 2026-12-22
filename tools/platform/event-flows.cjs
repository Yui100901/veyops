const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { fixture, eventually } = require('./fixture.cjs');
const { withNodeSession } = require('../node-management/host.cjs');
const { deviceCatalog } = require('../node-management/gateway-fixture.cjs');
const { authorize } = require('./flow-grants.cjs');
const { graph, publish } = require('./flow-fixture.cjs');

const read = (as, key, type) => ({ as, key, from: 'EVENT', type, onMissing: 'FAIL' });
async function test(driver) {
  await fixture(driver, async ({ bin, env, sql, serve }) => {
    let path, id, key, sensor;
    async function send(origin, temperature) {
      const body = JSON.stringify({
        messageId: randomUUID(),
        observedAt: Date.now(),
        capability: { key: 'climate.report', version: 1 },
        eventType: 'device.button',
        typeVersion: 1,
        level: 'INFO',
        data: { temperature, humidity: 44 },
      });
      for (let i = 0; i < 2; i++) {
        const response = await fetch(origin + '/api/v1/nodes/' + sensor.id + '/events', {
          method: 'POST',
          headers: { authorization: 'Bearer ' + key, 'content-type': 'application/json' },
          body,
        });
        assert.equal(response.status, 200);
      }
    }
    await withNodeSession(bin, env, async (ctx) => {
      const { get, call, post, origin, page, fit, snap } = ctx;
      const project = await post('projects', { name: '机房事件', slug: 'events' });
      const base = 'projects/' + project.id + '/execution-graph';
      const make = await deviceCatalog(ctx);
      sensor = await make('sensor', '按钮 A');
      const node = 'nodes/' + sensor.id;
      key = (
        await call(
          'POST',
          node + '/identities',
          {
            id: 'climate.report',
            version: 1,
            purpose: 'REPORT',
            action: 'ISSUE',
            expectedRevision: (await get(node)).revision,
          },
          200,
        )
      ).token;
      const grant = await authorize(ctx, project.id, {
        purpose: 'SUBSCRIBE',
        ref: { kind: 'NODE', module: 'nodes', id: sensor.id },
        capability: { id: 'climate.report', version: 1 },
        fields: ['temperature'],
      });
      await publish(
        ctx,
        base,
        graph(
          [
            ['start', 'START', '记录按钮', { start: { allowedSources: ['RESOURCE_EVENT'] } }],
            ['note', 'LOG', '成功', { message: '按钮已上报' }],
            [
              'end',
              'END',
              '事件输出',
              {
                reads: [
                  read('reading', 'number', 'NUMBER'),
                  read('source', 'resourceId', 'TEXT'),
                  read('trace', 'traceId', 'TEXT'),
                ],
              },
            ],
          ],
          [
            ['start', 'note'],
            ['note', 'end'],
          ],
        ),
      );
      path = base + '/event-triggers';
      await page.goto('/#/' + base + '?pane=draft&node=start');
      const panel = page.getByRole('region', { name: '资源事件订阅', exact: true }).first();
      const button = (name) => panel.getByRole('button', { name, exact: true });
      const show = button('资源事件订阅');
      await show.click();
      await button('添加事件订阅').click();
      await panel.getByLabel('订阅名称').fill('记录按钮温度');
      await panel.getByLabel('订阅授权').selectOption(grant.id);
      await panel.getByLabel('只读映射字段').selectOption('temperature');
      await panel.getByLabel('同一资源重入间隔（秒）').fill('0');
      await button('预检事件规则').click();
      await panel.getByText(/EVENT.number/).waitFor();
      assert.equal((await get(path)).items.length, 0);
      await button('确认启用订阅').click();
      await panel.getByText('最近投递', { exact: true }).waitFor();
      id = (await get(path)).items[0].id;
      await send(origin, 31.5);
      const latest = async () => {
        const d = (await get(path + '/' + id + '/history')).items[0];
        return d?.runStatus === 'SUCCESS' && d;
      };
      const d = await eventually(latest, 24000);
      assert.equal(d.duplicates, 1);
      const run = await get(base + '/runs/' + d.runId);
      assert.equal(run.trigger.number, 31.5);
      assert.equal(run.trigger.traceId, d.traceId);
      assert.equal(run.trigger.resourceId, sensor.id);
      assert.equal(run.trigger.humidity, undefined);
      await panel
        .getByRole('region', { name: '事件投递历史' })
        .getByRole('button', { name: '刷新数据' })
        .click();
      await panel.getByText(/重复 1 次/).waitFor();
      await panel.getByText('追踪与来源').click();
      await panel.getByText('追踪 ' + d.traceId, { exact: false }).waitFor();
      await fit();
      await snap(driver + '-event-rule');
      await page.setViewportSize({ width: 390, height: 844 });
      await fit();
      await page.setViewportSize({ width: 1460, height: 960 });
      await button('暂停订阅').click();
      await button('重新预检').waitFor();
      await send(origin, 29);
      await button('重新预检').click();
      await button('预检事件规则').click();
      await button('确认启用订阅').click();
      await eventually(async () => (await get(path)).items[0]?.revision === 3);
      await button('查看运行').click();
      await page.waitForURL(/[?&]run=[a-f0-9-]+/);
      await page
        .getByText(/资源事件 · device.button/)
        .first()
        .waitFor();
    });
    await serve({}, async (ctx) => {
      const count = async () =>
        Number(
          (
            await sql(
              "select count(*) as n from execution_flow_runs where trigger_type='RESOURCE_EVENT'",
            )
          )[0].n,
        );
      assert.equal(await count(), 1);
      await send(ctx.origin, 28);
      await eventually(
        async () =>
          (await ctx.get(path + '/' + id + '/history')).items.filter(
            (d) => d.runStatus === 'SUCCESS',
          ).length === 2,
        20000,
      );
      assert.equal(await count(), 2);
      assert.equal(Number((await sql('select count(*) as n from tasks'))[0].n), 0);
    });
    console.log(
      'PASS',
      driver,
      'event subscriptions, real HTTPS duplicate, committed worker, trace history, pause, recheck and restart',
    );
  });
}
(async () => {
  for (const driver of ['sqlite', 'postgres']) await test(driver);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
