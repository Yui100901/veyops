const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { fixture } = require('./fixture.cjs');
const { withNodeSession } = require('../node-management/host.cjs');
const { deviceCatalog } = require('../node-management/gateway-fixture.cjs');
const { graph, publish } = require('./flow-fixture.cjs');
const { authorize } = require('./flow-grants.cjs');
function definition(nodeId, grantId, logGrant) {
  const signal = (id, kind, title, queryId = 'sensor') => [
    id,
    kind,
    title,
    { resourceSignal: { queryId, ruleKey: queryId === 'sensor' ? 'roomTemp' : 'errorLog', title } },
  ];
  const graphDef = graph(
    [
      ['start', 'START', '温度检查'],
      [
        'sensor',
        'READ_PROPERTY',
        '实测温度',
        { resourceQuery: { nodeId, grantId, field: 'temperature', maxAgeSeconds: 300 } },
      ],
      [
        'decide',
        'CONDITION',
        '高于 30 °C',
        {
          reads: [
            {
              from: 'STEP',
              key: 'number',
              nodeId: 'sensor',
              type: 'NUMBER',
              as: 'value',
              onMissing: 'FAIL',
            },
          ],
          branch: { cases: [{ id: 'hot', op: 'GT', value: '30', label: '高温' }] },
        },
      ],
      signal('hot', 'OPEN_ALERT', '仓库高温'),
      signal('normal', 'RESOLVE_ALERT', '仓库温度恢复'),
      ['end', 'END', '完成'],
      ['logs', 'START', '查询异常'],
      [
        'entries',
        'QUERY_LOGS',
        '异常记录',
        {
          resourceQuery: {
            grantId: logGrant,
            nodeId,
            level: 'ERROR',
            windowSeconds: 300,
            limit: 8,
            contains: 'fault',
          },
        },
      ],
      signal('notice', 'NOTIFY', '发现设备异常', 'entries'),
      ['sent', 'END', '通知结束'],
    ],
    [
      ['start', 'sensor'],
      ['sensor', 'decide'],
      ['decide', 'hot', 'CASE:hot'],
      ['decide', 'normal', 'DEFAULT'],
      ['hot', 'end'],
      ['normal', 'end'],
      ['logs', 'entries'],
      ['entries', 'notice'],
      ['notice', 'sent'],
    ],
    [
      ['start', 'end'],
      ['logs', 'sent'],
    ],
  );
  graphDef.canvas.nodes.forEach((n, i) => {
    n.position = { x: 40 + (i % 6) * 198, y: i < 6 ? 48 : 250 };
  });
  return graphDef;
}

async function test(driver) {
  await fixture(driver, async ({ bin, env, serve, sql }) => {
    let sensor, base, key, hot, cycle;
    const step = (run, id) => run.nodes.find((n) => n.nodeId === id);
    const run = async (ctx, id) => {
      const path = base + '/flows/' + id;
      const plan = await ctx.post(path + '/preview', { version: 1 });
      const data = await ctx.post(path + '/run', {
        version: 1,
        expectedConfigurationHash: plan.configurationHash,
        idempotencyKey: randomUUID(),
      });
      assert.equal(data.status, 'SUCCESS');
      return data;
    };
    async function send(ctx, kind, payload) {
      const response = await fetch(ctx.origin + '/api/v1/nodes/' + sensor.id + '/' + kind, {
        method: 'POST',
        headers: { authorization: 'Bearer ' + key, 'content-type': 'application/json' },
        body: JSON.stringify({
          capability: { key: 'climate.report', version: 1 },
          observedAt: Date.now(),
          messageId: randomUUID(),
          ...payload,
        }),
      });
      assert.equal(response.status, 200);
    }
    await serve({}, async (ctx) => {
      const project = await ctx.post('projects', { name: '仓库巡检', slug: 'warehouse' });
      base = 'projects/' + project.id + '/execution-graph';
      const device = await deviceCatalog(ctx);
      sensor = await device('sensor', '仓库温湿度计');
      key = (
        await ctx.call(
          'POST',
          'nodes/' + sensor.id + '/identities',
          {
            id: 'climate.report',
            version: 1,
            purpose: 'REPORT',
            action: 'ISSUE',
            expectedRevision: (await ctx.get('nodes/' + sensor.id)).revision,
          },
          200,
        )
      ).token;
      const permit = async (purpose) =>
        (
          await authorize(ctx, project.id, {
            purpose,
            ref: { module: 'nodes', kind: 'NODE', id: sensor.id },
            capability: { id: 'climate.report', version: 1 },
            fields: ['temperature'],
          })
        ).id;
      await publish(ctx, base, definition(sensor.id, await permit('READ'), await permit('LOG')));
      await send(ctx, 'reports', { data: { temperature: 35.5, humidity: 58 } });
      hot = await run(ctx, 'start');
      cycle = step(hot, 'hot').output.alertId;
      assert(cycle);
      await send(ctx, 'logs', {
        level: 'ERROR',
        message: 'temperature fault password=do-not-store',
      });
      const logged = await run(ctx, 'logs');
      assert.equal(step(logged, 'notice').output.delivered, 1);
      assert(!JSON.stringify(logged).includes('do-not-store'));
    });
    await withNodeSession(bin, env, async (ctx) => {
      const { get, page, snap, fit } = ctx;
      const url = '/#/' + base;
      for (const [id, name] of [
        ['start', 'hot'],
        ['logs', 'notice'],
      ])
        assert.equal(step(await run(ctx, id), name).output.disposition, 'DUPLICATE');
      await send(ctx, 'reports', { data: { temperature: 26, humidity: 60 } });
      const cool = await run(ctx, 'start');
      assert.equal(step(cool, 'normal').output.alertId, cycle);
      const inbox = await get('notifications');
      assert.equal(inbox.items.filter((n) => n.stage === 'FLOW').length, 3);
      await page.goto(url + '?pane=draft&node=sensor');
      await page.getByLabel('查询授权').waitFor();
      assert.equal(await page.getByLabel('属性字段').inputValue(), 'temperature');
      await fit();
      await snap(driver + '-query');
      await page.goto(url + '?pane=draft&node=hot');
      await page.getByLabel('上游查询证据').waitFor();
      await fit();
      await snap(driver + '-alert');
      await page.goto('/#/notifications');
      const href = inbox.items.find((n) => n.href?.includes('run=' + hot.id)).href;
      await page.locator('a[href="' + href + '"]').click();
      await page.getByText('告警编号 ' + cycle, { exact: true }).waitFor();
      await fit();
      await snap(driver + '-cycle');
      await page.getByRole('link', { name: /恢复记录 ·/ }).click();
      await page.waitForURL((u) => u.hash.includes(cool.id));
      await page.getByRole('link', { name: '查看查询证据' }).click();
      await page.getByText(/查询证据 · 有效/).waitFor();
      await page.setViewportSize({ width: 390, height: 844 });
      await fit();
      await snap(driver + '-evidence');
      await page.setViewportSize({ width: 1400, height: 940 });
      await page.goto('/#/servers');
      await page.getByRole('button', { name: '维护窗口', exact: true }).click();
      await page.getByRole('button', { name: '新建窗口' }).click();
      await page.getByLabel('范围类型').selectOption('NODE');
      await page.getByLabel('设备节点', { exact: true }).selectOption(sensor.id);
      await page.locator('input[name=reason]').fill('现场校准');
      await page.getByRole('button', { name: '预览覆盖范围' }).click();
      await page.getByText(/仓库温湿度计 · 设备节点/).waitFor();
      await fit();
      await snap(driver + '-maintenance');
      await page.getByRole('button', { name: '确认创建' }).click();
      await page.getByText('设备 · 仓库温湿度计', { exact: true }).waitFor();
      await send(ctx, 'logs', { level: 'ERROR', message: 'fault during maintenance' });
      assert.equal(step(await run(ctx, 'logs'), 'notice').output.disposition, 'MAINTENANCE');
    });
    assert.equal((await sql('select id from servers')).length, 0);
    assert.equal((await sql('select id from tasks')).length, 0);
    assert.equal((await sql('select id from notification_mail')).length, 0);
    assert.equal(
      (await sql("select id from operations_notices where event_key like 'flow-result:signal:%'"))
        .length,
      3,
    );
    console.log(
      driver,
      'PASS authorized property/log steps, durable deduplication, incident links and maintenance',
    );
  });
}
(async () => {
  for (const driver of ['sqlite', 'postgres']) await test(driver);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
