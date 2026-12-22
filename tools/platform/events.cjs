const assert = require('node:assert/strict');
const { fixture, eventually } = require('./fixture.cjs');
const { lab } = require('./mqtt-fixture.cjs');
const { defineLights, connectLight, sample } = require('./lighting.cjs');
const { withNodeSession } = require('../node-management/host.cjs');
const { account } = require('../node-management/fixtures.cjs');
async function test(driver) {
  await fixture(driver, async ({ bin, env, root, serve, sql }) =>
    lab(root, {}, async ({ trust, open, secret, config }) => {
      let node;
      await withNodeSession(bin, { ...env, ...trust }, async (ctx) => {
        const { get, post, page, call, fit, snap } = ctx;
        [node] = await defineLights(ctx, { count: 1 });
        const key = await post('credentials', {
          name: 'MQTT',
          type: 'API_KEY',
          secret: { apiKey: secret },
        });
        const ep = await post('node-mqtt', { name: '接入', config, credentialId: key.id });
        await connectLight(ctx, node, ep.id);
        await eventually(async () => (await get('node-mqtt'))[0].health.state === 'ONLINE', 18000);
        const sensor = await open(node.externalId);
        const events = 'nodes/' + node.id + '/events';
        const msg = {
          ...sample('click-1', 23),
          type: 'EVENT',
          eventType: 'device.button',
          typeVersion: 1,
          level: 'INFO',
        };
        assert.ok(await sensor.publish(msg));
        assert.ok(await sensor.publish(msg));
        await eventually(
          async () => (await get(events + '?eventType=device.button')).items.length === 1,
        );
        const project = await post('projects', { name: '照明事件', slug: 'lighting-events' });
        const observer = await account(ctx, 'observer', 'VIEWER', true);
        const path = 'users/' + observer.user.id + '/access';
        await call('PUT', path, { ...(await get(path)), projectIds: [project.id] }, 200);
        await observer.login();
        const grants = 'projects/' + project.id + '/resources/grants';
        const grant = async (subjectId, purpose) => {
          const terms = {
            subjectId,
            ref: { kind: 'NODE', module: 'nodes', id: node.id },
            purpose,
            fields: ['temperature'],
            capability: { id: 'climate.report', version: 1 },
          };
          const preview = await call('POST', grants + '/preview', { terms }, 200);
          const result = await post(grants, { terms, stamp: preview.stamp });
          return grants + '/' + result.id;
        };
        const sub = await grant(observer.user.id, 'SUBSCRIBE');
        const me = await get('auth/me');
        const notification = await grant(me.id, 'SUBSCRIBE');
        await post(notification + '/event-subscriptions', {
          eventType: 'device.button',
          typeVersion: 1,
          destination: 'NOTICE',
        });
        const scoped = observer.page;
        await scoped.goto('/#/approvals');
        await scoped.getByRole('button', { name: '管理事件订阅' }).click();
        await scoped.getByLabel('事件类型', { exact: true }).fill('device.button');
        await scoped.getByRole('button', { name: '订阅', exact: true }).click();
        await scoped.getByText('最近投递').waitFor();
        const second = { ...msg, messageId: 'click-2', observedAt: Date.now() };
        assert.ok(await sensor.publish(second));
        assert.ok(await sensor.publish(second));
        await scoped.getByText(/已投递/).waitFor({ timeout: 18000 });
        await scoped.getByText('device.button', { exact: true }).click();
        await scoped.getByText('事件编号 click-2', { exact: true }).waitFor();
        assert.equal((await observer.context.request.get('/api/v1/' + events)).status(), 403);
        assert.equal(
          (await observer.context.request.get('/api/v1/' + sub + '/events')).status(),
          403,
        );
        await call('POST', sub + '/revoke', { expectedRevision: 1 }, 200);
        assert.equal(
          (await observer.context.request.get('/api/v1/' + sub + '/event-subscriptions')).status(),
          403,
        );
        await observer.context.close();
        const count = await sql(
          "select count(*) as n from operations_notices where event_key like 'resource-event/%'",
        );
        assert.equal(Number(count[0].n), 1);
        await page.goto('/#/nodes?nodeId=' + node.id);
        const panel = page.getByRole('region', { name: '事件时间线' });
        await panel.getByRole('button', { name: /事件时间线/ }).click();
        await panel.getByLabel('事件类型筛选').fill('device.button');
        await panel.getByRole('button', { name: '筛选' }).click();
        await panel.getByText('device.button', { exact: true }).first().click();
        await panel.getByText('事件编号 click-2', { exact: true }).waitFor();
        await page.setViewportSize({ width: 390, height: 844 });
        await fit();
        await snap(driver + '-timeline');
        await panel.getByLabel('事件等级').selectOption('ERROR');
        await panel.getByText(/没有匹配事件/).waitFor();
      });
      await serve(trust, async ({ get }) => {
        const r = await get('nodes/' + node.id + '/events?eventType=device.button');
        assert.equal(r.items.length, 2);
        const rows = await sql("select * from resource_event_deliveries where status='DELIVERED'");
        assert.equal(rows.length, 2);
        assert.ok(rows.every((x) => Number(x.attempts) === 1));
      });
      console.log(
        'PASS',
        driver,
        'MQTT button duplicate + second click, scoped inbox, revocation, one notification, timeline filters, restart',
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
