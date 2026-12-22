import assert from 'node:assert/strict';
import { withNodeSession } from '../node-management/host.cjs';
import { deviceCatalog } from '../node-management/gateway-fixture.cjs';
import { fixture } from './fixture.cjs';
import { authorize } from './flow-grants.cjs';
async function verify(driver) {
  await fixture(driver, async ({ bin, env, sql }) => {
    let project;
    const basic = 'core,access,resources,projects,nodes,telemetry';
    await withNodeSession(bin, { ...env, VEYOPS_MODULES: basic }, async (ctx) => {
      const { page, fit, snap } = ctx;
      const requests = [];
      page.on('request', (r) => requests.push(new URL(r.url()).pathname));
      const sensor = await (await deviceCatalog(ctx))('sensor', '北区传感器');
      await page.goto('/#/projects/new');
      await page.locator('option[value="resources"]').waitFor({ state: 'attached' });
      await page.locator('input[name=name]').fill('北区设备');
      await page.locator('input[name=slug]').fill('north');
      const button = (name) => page.getByRole('button', { name, exact: true });
      const tab = (name) =>
        page.locator('.project-entry-nav').getByRole('link', { name, exact: true });
      const result = page.waitForResponse(
        (r) => r.request().method() === 'POST' && r.url().endsWith('/projects'),
      );
      await button('创建项目').click();
      const response = await result;
      assert.equal(response.status(), 201);
      project = (await response.json()).data.id;
      await page.waitForURL('**/projects/' + project + '/overview**');
      await page.getByText('项目概览', { exact: true }).waitFor();
      assert.equal(await tab('执行图').count(), 0);
      assert.equal(await tab('服务').count(), 0);
      await fit();
      await snap(driver + '-basic');
      await tab('资源').click();
      await page.getByLabel('查找资源').fill('北区传感器');
      await button('选择').click();
      await button('确认引用').click();
      await page.getByText(/手动引用/).waitFor();
      const grant = await authorize(ctx, project, {
        ref: { module: 'nodes', kind: 'NODE', id: sensor.id },
        purpose: 'READ',
        fields: ['temperature'],
        capability: { id: 'climate.report', version: 1 },
      });
      assert.equal(grant.status, 'ACTIVE');
      await tab('权限').click();
      await page.getByText('项目资源授权', { exact: true }).waitFor();
      await page
        .getByText(/climate.report/)
        .first()
        .waitFor();
      await tab('变量').click();
      await page.getByText('项目公共变量', { exact: true }).waitFor();
      await tab('资源').click();
      await button('解除引用').click();
      await page.getByText(/将撤销本项目 1 项关联授权/).waitFor();
      await fit();
      await snap(driver + '-impact');
      await button('确认解除').click();
      await page.getByText('尚未引用资源', { exact: true }).waitFor();
      assert.equal((await ctx.get('nodes/' + sensor.id)).id, sensor.id);
      await tab('项目配置').click();
      await button('删除项目').click();
      await button('确认删除项目').click();
      await button('已归档').click();
      await button('恢复项目').click();
      await page.getByRole('link', { name: '北区设备', exact: true }).click();
      await page.getByText('项目概览', { exact: true }).waitFor();
      assert.deepEqual(
        requests.filter((p) =>
          /\/(delivery-context|delivery-flows|execution-graph|execution-settings|services|git-sources|repositories|environments|artifacts)(\/|$)/.test(
            p,
          ),
        ),
        [],
      );
      for (const table of [
        'execution_graphs',
        'repositories',
        'services',
        'environments',
        'project_environment_sets',
      ]) {
        assert.equal(
          (await sql('select * from ' + table + ' where project_id=?', project)).length,
          0,
          table,
        );
      }
    });
    await withNodeSession(bin, env, async ({ page, fit, snap, get, post }) => {
      const path = 'projects/' + project;
      await page.goto('/#/' + path + '/overview');
      const toggle = page.getByRole('checkbox', { name: /执行链/ });
      await toggle.check();
      await page.getByRole('button', { name: '保存项目功能' }).click();
      await page.getByText('项目功能已保存').waitFor();
      await page.locator('.project-entry-nav').getByRole('link', { name: '执行图' }).click();
      await page.locator('.project-workspace-summary').waitFor();
      assert.equal((await get(path + '/execution-graph')).draft.canvas.nodes.length, 0);
      await page.locator('.project-entry-nav').getByRole('link', { name: '触发器' }).click();
      await page.getByText('请先在执行图中发布入口。').waitFor();
      await page.setViewportSize({ width: 390, height: 844 });
      await fit();
      await snap(driver + '-triggers');
      await page.setViewportSize({ width: 1460, height: 960 });
      const original = await post('projects', {
        name: '原有构建项目',
        slug: 'build-compat',
        services: [{ slug: 'api', name: '构建服务' }],
      });
      const base = 'projects/' + original.id;
      assert.ok((await get(base + '/execution-graph')).draft.canvas.nodes.length > 0);
      await page.goto('/#/' + base + '?section=deployment&serviceId=' + original.services[0].id);
      await page
        .locator('.project-resources')
        .getByText('构建服务', { exact: true })
        .first()
        .waitFor();
      await page.goto('/#/' + base + '/delivery?tab=deployments');
      await page.locator('.project-delivery').waitFor();
      await fit();
      await snap(driver + '-delivery');
      await page.goto('/#/' + base + '/execution-graph?pane=draft');
      await page.locator('.project-entry-nav [aria-current=page]').getByText('执行图').waitFor();
      await fit();
      assert.equal(
        (await sql('select * from execution_graphs where project_id=?', project)).length,
        1,
      );
    });
    console.log(
      driver,
      'PASS project lifecycle, grant isolation, deferred canvas, no delivery calls',
    );
  });
}
(async () => {
  for (const d of ['sqlite', 'postgres']) await verify(d);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
