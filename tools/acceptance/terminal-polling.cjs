const assert = require('node:assert/strict');
const { resolve, basename, join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

// Run against a populated test instance with at least one successful task and flow.
async function main() {
  const origin = new URL(process.env.VEYOPS_ACCEPT_URL).origin;
  const browser = await chromium.launch({ channel: process.env.BROWSER_CHANNEL || 'chrome' });
  try {
    const context = await browser.newContext();
    const login = await context.request.post(origin + '/api/v1/auth/login', {
      data: {
        username: process.env.VEYOPS_ACCEPT_USER,
        password: process.env.VEYOPS_ACCEPT_PASSWORD,
      },
    });
    assert(login.ok(), 'Test user login failed');
    const projectResponse = await context.request.get(origin + '/api/v1/project-catalog');
    assert(projectResponse.ok());
    const projects = await projectResponse.json();
    const available = new Set(projects.data.projects.map((p) => p.id));
    const isVisibleFlow = (r) => r.type === 'EXECUTION_FLOW' && available.has(r.projectId);
    const records = [];
    let before;
    do {
      const params = { status: 'SUCCESS', ...(before ? { before } : {}) };
      const response = await context.request.get(origin + '/api/v1/tasks/center', { params });
      assert(response.ok());
      const { data } = await response.json();
      records.push(...data.items);
      before = data.nextBefore;
    } while (
      before &&
      (!records.some(isVisibleFlow) || !records.some((r) => r.type !== 'EXECUTION_FLOW'))
    );
    const flow = records.find(isVisibleFlow);
    const task = records.find((r) => r.type !== 'EXECUTION_FLOW');
    assert(flow && task, 'A completed task and flow are required');
    if (process.env.VEYOPS_ACCEPT_LOCAL_WEB) {
      const dist = resolve(__dirname, '../../apps/web/dist');
      await context.route(origin + '/', (route) =>
        route.fulfill({ path: join(dist, 'index.html') }),
      );
      await context.route(origin + '/assets/*', (route) =>
        route.fulfill({
          path: join(dist, 'assets', basename(new URL(route.request().url()).pathname)),
        }),
      );
      await context.route(origin + '/api/v1/**', async (route) =>
        route.fulfill({ response: await route.fetch() }),
      );
    }
    async function verify(path, resource) {
      const page = await context.newPage();
      let count = 0;
      page.on('request', (req) => {
        if (new URL(req.url()).pathname.startsWith('/api/v1' + resource)) count++;
      });
      await page.goto(origin + '/#' + path);
      const refresh = page.getByRole('button', { name: '刷新数据', exact: true }).first();
      await refresh.waitFor().catch(async (error) => {
        throw new Error(
          path + ' ' + (await page.locator('body').innerText()).slice(0, 420) + ' ' + error.message,
        );
      });
      await page.getByText('成功', { exact: true }).first().waitFor();
      await delay(1500);
      const initial = count;
      assert(initial > 0);
      assert.equal(await page.evaluate(() => document.visibilityState), 'visible');
      await delay(30500);
      assert.equal(count, initial, 'Terminal record continued polling: ' + path);
      const manual = page.waitForRequest(
        (req) => new URL(req.url()).pathname === '/api/v1' + resource,
      );
      await refresh.click();
      await manual;
      console.log('PASS: terminal record stayed idle for 30s and refreshed on request', path);
      await page.close();
    }
    await Promise.all([
      verify('/tasks/' + task.id, '/tasks/' + task.id),
      verify(
        '/tasks/flows/' + flow.projectId + '/' + flow.id,
        '/projects/' + flow.projectId + '/execution-graph/runs/' + flow.id,
      ),
    ]);
  } finally {
    await browser.close();
  }
}
main().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
