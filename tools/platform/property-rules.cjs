const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { fixture } = require('./fixture.cjs');
const { withNodeSession } = require('../node-management/host.cjs');
const { deviceCatalog } = require('../node-management/gateway-fixture.cjs');
const { account } = require('../node-management/fixtures.cjs');
const { authorize } = require('./flow-grants.cjs');

async function test(driver) {
  await fixture(driver, async ({ bin, env, sql }) =>
    withNodeSession(bin, env, async (ctx) => {
      const { origin, call, get, post } = ctx;
      const project = await post('projects', { name: '冷库监测', slug: 'freezer' });
      const subject = await account(ctx, 'watcher', 'VIEWER', true);
      const accountPath = 'users/' + subject.user.id + '/access';
      await call(
        'PUT',
        accountPath,
        { ...(await get(accountPath)), projectIds: [project.id] },
        200,
      );
      await subject.login();
      const device = await deviceCatalog(ctx);
      const sensor = await device('sensor', '冷库温湿度计');
      const node = 'nodes/' + sensor.id;
      const token = (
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
      const permit = await authorize(ctx, project.id, {
        subjectId: subject.user.id,
        purpose: 'SUBSCRIBE',
        ref: { kind: 'NODE', module: 'nodes', id: sensor.id },
        capability: { id: 'climate.report', version: 1 },
        fields: ['temperature'],
      });
      const grantPath = 'projects/' + project.id + '/resources/grants/' + permit.id;
      const path = '/api/v1/' + grantPath + '/property-rules';
      const send = async (temperature) => {
        const r = await fetch(origin + '/api/v1/' + node + '/reports', {
          method: 'POST',
          headers: { authorization: 'Bearer ' + token, 'content-type': 'application/json' },
          body: JSON.stringify({
            messageId: randomUUID(),
            observedAt: Date.now(),
            capability: { key: 'climate.report', version: 1 },
            data: { temperature, humidity: 60 },
          }),
        });
        assert.equal(r.status, 200);
      };
      const page = subject.page;
      await page.goto('/#/approvals');
      const panel = page.getByRole('region', { name: '属性触发规则' });
      const click = (name) => panel.getByRole('button', { name, exact: true }).click();
      const fill = (name, v) => panel.getByLabel(name, { exact: true }).fill(String(v));
      await click('属性触发规则');
      await click('新建规则');
      assert.equal(await panel.locator('select').first().locator('option').count(), 1);
      await fill('触发阈值', 30);
      await fill('低于此值恢复', 28);
      await fill('持续时间（秒）', 0);
      await click('创建并启用');
      await panel.getByText(/等待首个新样本/).waitFor();
      const request = subject.context.request;
      const read = async () => (await (await request.get(path)).json()).data.items[0];
      const rule = await read();
      assert.equal(rule.condition.reminderSeconds, 1800);
      assert.equal((await ctx.context.request.get(path)).status(), 403);
      await send(31);
      assert.equal((await read()).states[0].window.lastEvent, 'property.triggered');
      await send(32);
      const region = panel.getByRole('button', { name: /刷新/ });
      await region.click();
      await panel.getByText(/未到提醒时间/).waitFor();
      await page.setViewportSize({ width: 390, height: 844 });
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
      await send(27);
      await region.click();
      await panel.getByText(/已恢复/).waitFor();
      await click('编辑规则');
      await panel.getByLabel('判断方式').selectOption('CHANGE');
      await click('保存规则');
      await panel.getByText(/重新计时/).waitFor();
      await send(27);
      await send(26);
      assert.equal((await read()).states[0].window.lastEvent, 'property.changed');
      await click('停用规则');
      await panel.getByText(/已停用/).waitFor();
      await send(28);
      await click('启用规则');
      await panel.getByText(/重新计时/).waitFor();
      await send(31);
      await call('POST', grantPath + '/revoke', { expectedRevision: 1 }, 200);
      await send(25);
      assert.equal((await request.get(path)).status(), 403);
      const events = await sql(
        "select event_type from resource_events where origin='PROPERTY' order by received_at",
      );
      assert.deepEqual(
        events.map((e) => e.event_type),
        ['property.triggered', 'property.recovered', 'property.changed'],
      );
      assert.equal(Number((await sql('select count(*) as n from execution_flow_runs'))[0].n), 0);
      await subject.context.close();
      console.log(
        'PASS',
        driver,
        'property rule create/update/disable, restricted viewer, revocation, responsive layout and three guarded events',
      );
    }),
  );
}
(async () => {
  for (const db of ['sqlite', 'postgres']) await test(db);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
