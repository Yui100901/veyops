// Run after building apps/web. The browser uses a local fixture for API responses.
const assert = require('node:assert/strict');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

const origin = 'http://project-catalog.test';
const dist = path.resolve(__dirname, '../../apps/web/dist');
const all = Array.from({ length: 12 }, (_, i) => {
  const id = '00000000-0000-4000-8000-' + String(i + 1).padStart(12, '0');
  const name = 'Project ' + String(i + 1).padStart(2, '0');
  return { id, name, slug: 'app-' + i, tags: [], services: [] };
});
const summaryIds = (url) => new URL(url).searchParams.get('projectIds')?.split(',');

async function main() {
  const browser = await chromium.launch({
    ...(process.env.BROWSER_EXECUTABLE_PATH
      ? { executablePath: process.env.BROWSER_EXECUTABLE_PATH }
      : { channel: process.env.BROWSER_CHANNEL || 'chrome' }),
  });
  try {
    const context = await browser.newContext();
    const batches = [];
    await context.route(origin + '/**', (route) => {
      const url = new URL(route.request().url());
      const reply = (data) => route.fulfill({ json: { data } });
      if (!url.pathname.startsWith('/api/'))
        return route.fulfill({
          path: path.join(dist, url.pathname === '/' ? 'index.html' : url.pathname),
        });
      if (url.pathname.endsWith('/auth/me'))
        return reply({ id: 'reader', username: 'reader', role: 'VIEWER' });
      if (url.pathname.endsWith('/project-catalog')) {
        const matching = all.filter((p) => p.name.includes(url.searchParams.get('q') || ''));
        const pageSize = Number(url.searchParams.get('pageSize'));
        assert.equal(pageSize, 10);
        const page = Math.max(
          1,
          Math.min(Number(url.searchParams.get('page')), Math.ceil(matching.length / pageSize)),
        );
        return reply({
          projects: matching.slice((page - 1) * pageSize, page * pageSize),
          tags: [],
          page,
          pageSize,
          total: matching.length,
        });
      }
      if (url.pathname.endsWith('/delivery-flows')) {
        const ids = summaryIds(url);
        batches.push(ids);
        return reply((ids || []).map((projectId) => ({ projectId, flows: [] })));
      }
      return reply([]);
    });

    const page = await context.newPage();
    const waitBatch = (ids) =>
      page.waitForResponse((res) => summaryIds(res.url())?.join() === ids.join());
    const first = all.slice(0, 10).map((p) => p.id);
    const second = all.slice(10).map((p) => p.id);
    const one = [all[11].id];
    await Promise.all([waitBatch(first), page.goto(origin + '/#/projects')]);
    await Promise.all([waitBatch(second), page.getByRole('button', { name: '下一页' }).click()]);
    const projectLink = await page
      .getByRole('link', { name: all[10].name, exact: true })
      .getAttribute('href');
    assert.equal(new URLSearchParams(projectLink.split('?')[1]).get('originQuery'), 'page=2');
    await page.getByLabel('搜索项目').fill(all[11].name);
    await Promise.all([waitBatch(one), page.getByRole('button', { name: '应用筛选' }).click()]);
    assert.equal(new URL(page.url()).hash, '#/projects?q=Project+12');
    await page.getByLabel('搜索项目').fill('unknown');
    await page.getByRole('button', { name: '应用筛选' }).click();
    await page.getByText('没有匹配的项目').waitFor();
    assert.deepEqual(batches, [first, second, one]);
    await Promise.all([waitBatch(one), page.goBack()]);
    await Promise.all([waitBatch(second), page.goBack()]);

    // Respond to the previous page only after the current page has rendered its own summaries.
    let release, notify;
    const held = new Promise((resolve) => {
      release = resolve;
    });
    const requested = new Promise((resolve) => {
      notify = resolve;
    });
    await page.route('**/delivery-flows?*', async (route) => {
      if (summaryIds(route.request().url())?.[0] !== first[0]) return route.fallback();
      notify();
      await held;
      await route.fulfill({ status: 503, json: { error: { message: 'previous page failed' } } });
    });
    await page.getByRole('button', { name: '上一页' }).click();
    await requested;
    await Promise.all([waitBatch(second), page.getByRole('button', { name: '下一页' }).click()]);
    const staleResponse = waitBatch(first);
    release();
    await (await staleResponse).finished();
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))),
    );
    assert.equal(await page.locator('.project-card').count(), second.length);
    assert.equal(await page.getByText(/previous page failed/).count(), 0);
    console.log(
      'PASS scoped project summaries, pagination, search, empty result, return navigation and a late response.',
    );
  } finally {
    await browser.close();
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
