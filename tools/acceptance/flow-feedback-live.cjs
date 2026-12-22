// Invoked by TestFlowFeedbackBrowser against a fresh loopback fixture. The
// browser loads the production bundle and uses the unmodified Go API.
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');
const { base, readerId, runId, password } = JSON.parse(readFileSync(0, 'utf8'));
assert.match(base, /^http:\/\/127\.0\.0\.1:\d+$/);
const api = base + '/api/v1/';

async function main() {
  const browser = await chromium.launch({ executablePath: process.env.BROWSER_EXECUTABLE_PATH });
  try {
    const errors = [];
    async function session(username) {
      const ctx = await browser.newContext();
      ctx.setDefaultTimeout(9000);
      await ctx.route('**/*', (route) =>
        new URL(route.request().url()).origin === base ? route.continue() : route.abort(),
      );
      const response = await ctx.request.post(api + 'auth/login', { data: { username, password } });
      assert.equal(response.status(), 201);
      const page = await ctx.newPage();
      page.on('pageerror', (err) => errors.push(err.message));
      return page;
    }
    const history = api + 'access/history/' + runId;
    async function checkHidden(page) {
      await page.goto(base + '/#/notifications');
      await page.getByText('暂无匹配的通知').waitFor();
      await page.getByRole('link', { name: '通知', exact: true }).waitFor();
      assert.equal((await page.request.get(history)).status(), 404);
      const count = await (await page.request.get(api + 'notifications/unread-count')).json();
      assert.equal(count.data.unreadCount, 0);
      assert.doesNotMatch(
        await page.locator('body').innerText(),
        /ScopePilot|SampleCompile|PRIVATE_LOG/,
      );
    }
    const reader = await session('handover');
    const denied = await session('unassigned');
    const admin = await session('manager');
    await reader.goto(base + '/#/notifications');
    await reader.getByRole('link', { name: '通知，1 条未读' }).waitFor();
    await reader.getByText(/ScopePilot · 构建失败/).waitFor();
    await checkHidden(denied);
    const read = reader.waitForResponse(
      (res) => res.url().endsWith('/read') && res.request().method() === 'PATCH',
    );
    await reader.getByRole('button', { name: '标为已读', exact: true }).click();
    assert.equal((await read).status(), 200);
    await reader.getByRole('link', { name: '通知', exact: true }).waitFor();
    await reader.getByRole('link', { name: '查看运行', exact: true }).click();
    const detail = reader.getByRole('dialog', { name: '运行详情' });
    await detail
      .getByText(/SampleCompile/)
      .first()
      .waitFor();
    assert.match(await detail.innerText(), /refs\/heads\/release\/scope/);
    assert.doesNotMatch(await reader.locator('body').innerText(), /PRIVATE_LOG/);
    assert.equal((await reader.request.get(history)).status(), 200);
    const scopeURL = api + 'users/' + readerId + '/access';
    const scope = (await (await admin.request.get(scopeURL)).json()).data;
    assert.equal(scope.historyEnvironmentIds.length, 1);
    const update = await admin.request.put(scopeURL, {
      data: { ...scope, historyEnvironmentIds: [] },
    });
    assert.equal(update.status(), 200);
    assert.equal((await reader.request.get(history)).status(), 401);
    // Leave the open modal untouched. Its normal refresh must invalidate
    // the session and remove the previous user's in-memory detail.
    await reader.getByRole('heading', { name: '登录工作空间' }).waitFor({ timeout: 25000 });
    await detail.waitFor({ state: 'detached' });
    assert.doesNotMatch(
      await reader.locator('body').innerText(),
      /ScopePilot|SampleCompile|PRIVATE_LOG/,
    );
    await checkHidden(await session('handover'));
    assert.deepEqual(errors, []);
    console.log('Allowed, denied and revoked sessions passed with the live Go API.');
  } finally {
    await browser.close();
  }
}
main().catch((err) => {
  console.error(err.message);
  process.exitCode = 1;
});
