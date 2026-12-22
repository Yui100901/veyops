const assert = require('node:assert/strict');
const { fixture, eventually } = require('./fixture.cjs');
const { lab } = require('./mqtt-fixture.cjs');
const { defineLights, connectLight } = require('./lighting.cjs');
const { withNodeSession } = require('../node-management/host.cjs');
const { account } = require('../node-management/fixtures.cjs');
async function test(driver) {
  await fixture(driver, async ({ bin, env, root, serve, sql }) =>
    lab(root, {}, async ({ trust, open, secret, config }) => {
      let base;
      await withNodeSession(bin, { ...env, ...trust }, async (ctx) => {
        const { get, call, post, page, fit, snap } = ctx;
        const [node] = await defineLights(ctx, {
          count: 1,
          telemetry: { policy: { reportMode: 'DELTA' } },
        });
        base = 'nodes/' + node.id;
        const key = await post('credentials', {
          name: 'Broker',
          type: 'API_KEY',
          secret: { apiKey: secret },
        });
        const ep = await post('node-mqtt', { name: '日志通道', config, credentialId: key.id });
        await connectLight(ctx, node, ep.id);
        await eventually(async () => (await get('node-mqtt'))[0].health.state === 'ONLINE', 18000);
        const sender = await open(node.externalId);
        const logs = base + '/logs';
        const panel = page.getByRole('region', { name: '资源日志' });
        const button = (p, name) =>
          p.getByRole('button', { name, exact: typeof name === 'string' });
        await page.goto('/#/nodes?nodeId=' + node.id);
        await button(panel, /运行日志/).click();
        await button(panel, '日志提取规则').click();
        await panel.getByLabel('规则名称').fill('温度匹配');
        await panel.getByLabel('输出类型').selectOption('PROPERTY');
        await panel.getByLabel('匹配表达式').fill('temp=([^ ]+)');
        await panel.getByLabel('样例日志').fill('temp=25.5 password=sample-private');
        await button(panel, '预览提取').click();
        await panel.getByText(/已匹配 25.5/).waitFor();
        const preview = await panel.locator('output').innerText();
        assert.ok(!preview.includes('sample-private'));
        await button(panel, '发布规则').click();
        await panel.getByText('提取规则已发布').waitFor();
        const send = async (messageId, message) => {
          const m = {
            type: 'LOG',
            capability: { key: 'climate.report', version: 1 },
            level: 'INFO',
            messageId,
            message,
            observedAt: Date.now(),
          };
          assert.ok(await sender.publish(m));
          return m;
        };
        await send('notice', 'connected');
        await panel
          .locator('code')
          .filter({ hasText: 'connected' })
          .first()
          .waitFor({ timeout: 10000 });
        await button(panel, '暂停滚动').click();
        await send('bad', 'temp=NaN');
        const row = await send('good', 'temp=23.5 token=hide-private secret=' + secret);
        assert.ok(await sender.publish(row));
        const ready = await eventually(async () => {
          const data = await get(logs);
          return (
            data.items.length === 3 &&
            data.items.some((i) => i.matches.some((m) => m.status === 'APPLIED')) &&
            data
          );
        }, 18000);
        assert.ok(
          !JSON.stringify(ready).includes(secret) &&
            !JSON.stringify(ready).includes('hide-private'),
        );
        assert.equal((await get(base + '/reports')).items.length, 1);
        await button(panel, '续读最新日志').click();
        await panel.getByText('已提取', { exact: true }).first().waitFor({ timeout: 12000 });
        await panel.getByText('无效值', { exact: true }).first().waitFor();
        await panel.locator('summary').filter({ hasText: 'temp=23.5' }).click();
        await panel.getByText('日志编号 ' + ready.items[0].id).waitFor();
        await button(panel, '回放最近 100 条').click();
        await panel.getByText(/已加入历史回放 0 条/).waitFor();
        await page.setViewportSize({ width: 390, height: 844 });
        await fit();
        await snap(driver + '-logs');
        const project = await post('projects', { name: '日志项目', slug: 'logging' });
        const viewer = await account(ctx, 'log-viewer', 'VIEWER', true);
        const path = 'users/' + viewer.user.id + '/access';
        await call('PUT', path, { ...(await get(path)), projectIds: [project.id] }, 200);
        await viewer.login();
        const grants = 'projects/' + project.id + '/resources/grants';
        const terms = {
          subjectId: viewer.user.id,
          ref: { kind: 'NODE', module: 'nodes', id: node.id },
          purpose: 'LOG',
          capability: { id: 'climate.report', version: 1 },
        };
        const { stamp } = await call('POST', grants + '/preview', { terms }, 200);
        const permit = await post(grants, { terms, stamp });
        const scoped = viewer.page;
        await scoped.goto('/#/approvals');
        await button(scoped, /运行日志/).click();
        await scoped.getByText(/temp=23.5/).waitFor();
        assert.equal((await viewer.context.request.get('/api/v1/' + logs)).status(), 403);
        assert.equal(
          (await viewer.context.request.post('/api/v1/' + logs + '/rules', { data: {} })).status(),
          403,
        );
        const other = await viewer.context.newPage();
        await other.goto('/#/approvals');
        await button(other, /运行日志/).click();
        await other.getByText(/temp=23.5/).waitFor();
        await call('POST', grants + '/' + permit.id + '/revoke', { expectedRevision: 1 }, 200);
        for (const p of [other, scoped]) {
          await p.getByText(/temp=23.5/).waitFor({ state: 'detached', timeout: 10000 });
          await p
            .getByText(/有效授权/)
            .first()
            .waitFor();
        }
        await viewer.context.close();
      });
      await serve(trust, async ({ get }) => {
        assert.equal((await get(base + '/logs')).items.length, 3);
        const r = await get(base + '/reports');
        assert.equal(r.items.length, 1);
        assert.equal(r.series[0].data.temperature, 23.5);
        assert.equal(
          Number(
            (await sql("select count(*) as n from resource_log_matches where status='APPLIED'"))[0]
              .n,
          ),
          1,
        );
        assert.equal(Number((await sql('select count(*) as n from tasks'))[0].n), 0);
      });
      console.log(
        'PASS',
        driver,
        'MQTT log, preview & versioned extraction, redaction, pause/resume, replay, two readers, grant revocation and restart',
      );
    }),
  );
}
(async () => {
  for (const driver of ['sqlite', 'postgres']) await test(driver);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
