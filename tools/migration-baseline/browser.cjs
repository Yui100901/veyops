const assert = require('node:assert/strict');
const { writeFile } = require('node:fs/promises');
const { join } = require('node:path');
module.exports = async function record({ origin, project, out, taskId }) {
  const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');
  const browser = await chromium.launch(
    process.env.VEYOPS_CHROMIUM_EXECUTABLE
      ? { executablePath: process.env.VEYOPS_CHROMIUM_EXECUTABLE }
      : { channel: 'chrome' },
  );
  try {
    const context = await browser.newContext({ baseURL: origin });
    const page = await context.newPage();
    const requests = [],
      errors = [];
    page.on('pageerror', (e) => errors.push(e.message));
    page.on('response', (r) => {
      const url = new URL(r.url());
      if (url.pathname.startsWith('/api/v1/'))
        requests.push({
          method: r.request().method(),
          path: url.pathname.replaceAll(project, '{project}').replaceAll(taskId, '{task}'),
          status: r.status(),
        });
    });
    await page.goto('/#/projects');
    await page.getByLabel('用户名', { exact: true }).fill('root');
    await page.getByLabel('密码', { exact: true }).fill(process.env.ADMIN_PASSWORD);
    await page.getByRole('button', { name: '登录', exact: true }).click();
    await page.getByRole('link', { name: 'Phase Zero Project', exact: true }).first().waitFor();
    await page.goto('/#/projects/' + project + '/execution-graph?pane=draft');
    await page.getByRole('button', { name: '保存草稿', exact: true }).waitFor();
    await page
      .getByRole('option', { name: 'Draft only', exact: true })
      .first()
      .waitFor({ state: 'attached' });
    await page.goto('/#/tasks');
    await page.getByRole('link', { name: 'Baseline historical task', exact: true }).click();
    await page.getByText('历史任务完成', { exact: false }).first().waitFor();
    assert.deepEqual(errors, []);
    assert.ok(!requests.some((r) => r.status >= 500), 'server error during browser recording');
    await writeFile(
      join(out, 'browser.json'),
      JSON.stringify(
        { pages: ['login', 'projects', 'execution-graph', 'tasks', 'task-log'], requests },
        null,
        2,
      ) + '\n',
    );
  } finally {
    await browser.close();
  }
};
