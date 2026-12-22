const { fixture, eventually } = require('./fixture.cjs');
const { lab } = require('./mqtt-fixture.cjs');
const { defineLights, connectLight, dim, sample, feedback } = require('./lighting.cjs');
const { withNodeSession } = require('../node-management/host.cjs');
const assert = require('node:assert/strict');
const level = {
  key: 'brightness',
  label: '当前亮度',
  unit: '%',
  type: 'integer',
  min: 0,
  max: 100,
  property: 'SETTING',
  intervalSeconds: 60,
  setBy: { key: 'light.dim', version: 1, parameter: 'level', withinSeconds: 120 },
};
async function test(driver) {
  await fixture(driver, async ({ root, env, bin, serve, cli }) =>
    lab(root, {}, async ({ trust, open, config, secret }) => {
      let path, op;
      await withNodeSession(bin, { ...env, ...trust }, async (ctx) => {
        const { page, get, post, fit, snap } = ctx;
        const [lamp] = await defineLights(ctx, {
          count: 1,
          properties: [level],
          telemetry: { policy: { reportMode: 'DELTA' } },
        });
        path = 'nodes/' + lamp.id + '/reports';
        const key = await post('credentials', {
          name: 'MQTT',
          type: 'API_KEY',
          secret: { apiKey: secret },
        });
        const ep = await post('node-mqtt', { name: '照明', config, credentialId: key.id });
        await connectLight(ctx, lamp, ep.id);
        await eventually(async () => (await get('node-mqtt'))[0].health.state === 'ONLINE', 18000);
        const device = await open(lamp.externalId);
        const send = async (id, v, extra = {}) => {
          assert.ok(await device.publish(sample(id, 0, { data: { brightness: v }, ...extra })));
          await eventually(async () => (await get(path)).items.some((i) => i.messageId === id));
        };
        await send('initial', 50, { observedAt: Date.now() - 4000 });
        const work = await dim(ctx, lamp);
        op = work.op;
        const msg = await device.command();
        assert.equal(msg.command.parameters.level, 80);
        assert.equal(msg.command.operationId, op);
        async function state(want, actual = 50) {
          const res = await eventually(async () => {
            const r = await get(path);
            return r.settings[0]?.state === want && r;
          });
          assert.equal(res.series[0].data.brightness, actual);
          assert.equal(res.settings[0].expected, 80);
          assert.equal(res.settings[0].operationId, op);
        }
        assert.ok(await device.publish(feedback(op, 'ACCEPTED')));
        await state('ACCEPTED');
        const p = feedback(op);
        delete p.status;
        assert.ok(await device.publish({ ...p, type: 'PROGRESS', progress: 35 }));
        await state('EXECUTING');
        assert.ok(await device.publish(feedback(op)));
        await work.wait((_, t) => t.status === 'SUCCESS');
        await state('AWAITING_SAMPLE');
        await send('too-early', 80, { observedAt: Date.now() - 60000, operationId: op });
        await state('AWAITING_SAMPLE');
        const panel = page.locator('.node-reports');
        await page.goto('/#/nodes?nodeId=' + lamp.id);
        await panel.getByText('50%', { exact: true }).waitFor();
        await panel.locator('summary').filter({ hasText: '期望 80% · 等待实测' }).waitFor();
        await snap(driver + '-setpoint');
        await send('observed', 80, { operationId: op });
        await state('VERIFIED', 80);
        await page.reload();
        await panel.locator('summary').filter({ hasText: '期望 80% · 已核实一致' }).click();
        await panel.getByText('操作 ' + op, { exact: true }).waitFor();
        await page.setViewportSize({ width: 390, height: 844 });
        await fit();
        await snap(driver + '-observation');
        assert.equal(msg.effects, 1);
      });
      cli('migrate');
      await serve(trust, async ({ get }) => {
        const res = await get(path);
        assert.equal(res.settings[0].operationId, op);
        assert.equal(res.settings[0].state, 'VERIFIED');
        assert.equal(res.series[0].properties.brightness.messageId, 'observed');
        assert.equal(res.series[0].data.brightness, 80);
        assert.equal(res.items.length, 3);
      });
      console.log(
        'PASS',
        driver,
        '50 → 80, accepted, progress, success, delayed observation, verification & restart',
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
