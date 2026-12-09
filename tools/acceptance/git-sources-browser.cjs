const assert = require('node:assert/strict');
const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');
async function main() {
  const { origin, password, project, source } = JSON.parse(process.env.VEYOPS_GIT_SOURCE_FIXTURE);
  const browser = await chromium.launch(
    process.env.VEYOPS_CHROMIUM_EXECUTABLE
      ? { executablePath: process.env.VEYOPS_CHROMIUM_EXECUTABLE, args: ['--no-sandbox'] }
      : { channel: 'chrome' },
  );
  try {
    const ctx = await browser.newContext({
      baseURL: origin,
      viewport: { width: 1440, height: 1000 },
    });
    const api = async (method, path, data) => {
      const response = await ctx.request.fetch('/api/v1' + path, { method, data });
      assert.ok(response.ok(), method + ' ' + path + ' ' + response.status());
      return (await response.json()).data;
    };
    const user = await api('POST', '/auth/login', { username: 'root', password });
    if (user.passwordChangeRecommended) await api('POST', '/auth/dismiss-password-reminder');
    const path = '/projects/' + project + '/execution-graph';
    const graph = await api('GET', path);
    const start = graph.draft.canvas.nodes.find(
      (n) => n.type === 'START' && n.start?.sources?.length,
    );
    assert.ok(start);
    start.start.sources = [{ id: 'empty-one' }, { id: 'empty-two' }];
    await api('PUT', path + '/draft', {
      expectedRevision: graph.revision,
      definition: graph.draft,
    });
    const page = await ctx.newPage();
    page.setDefaultTimeout(9000);
    const failures = [];
    page.on('pageerror', (error) => failures.push(error.message));
    page.on('response', (r) => {
      if (r.status() >= 500)
        failures.push(r.request().method() + ' ' + new URL(r.url()).pathname + ' ' + r.status());
    });
    await page.goto('/#' + path + '?pane=draft&node=' + start.id);
    const button = (name) => page.getByRole('button', { name, exact: true });
    async function panel() {
      if (!(await button('从其他仓库添加').count()))
        await page
          .locator('button.graph-node[data-node-type="START"]')
          .filter({ hasText: start.name })
          .first()
          .click();
      await button('从其他仓库添加').first().waitFor();
    }
    await panel();
    await button('从其他仓库添加').nth(1).click();
    let dialog = page.getByRole('dialog');
    await dialog.getByRole('radio').first().waitFor();
    await dialog.getByRole('button', { name: '取消', exact: true }).click();
    assert.equal((await api('GET', '/projects/' + project)).repositories.length, 0);
    await button('从其他仓库添加').nth(1).click();
    dialog = page.getByRole('dialog');
    await dialog.getByRole('radio').first().check();
    await dialog.getByRole('button', { name: '加入项目并选用', exact: true }).click();
    await dialog.waitFor({ state: 'hidden' });
    const current = await api('GET', '/projects/' + project);
    assert.equal(current.repositories.length, 1);
    const id = current.repositories[0].id;
    const selectors = page.locator(
      '[data-graph-node-field="start.sources"] select[aria-label="项目仓库"]',
    );
    assert.equal(await selectors.nth(0).inputValue(), '');
    assert.equal(await selectors.nth(1).inputValue(), id);
    await button('从其他仓库添加并新增源码').click();
    dialog = page.getByRole('dialog');
    await dialog.getByRole('radio').last().check();
    await dialog.getByRole('button', { name: '加入项目并选用', exact: true }).click();
    await dialog.waitFor({ state: 'hidden' });
    const saved = page.waitForResponse(
      (r) => r.request().method() === 'PUT' && r.url().endsWith('/execution-graph/draft'),
    );
    await button('保存草稿').click();
    assert.ok((await saved).ok());
    const draft = (await api('GET', path)).draft.canvas;
    const rows = draft.nodes.find((n) => n.id === start.id).start.sources;
    assert.equal(rows.length, 3);
    assert.equal(rows[1].repositoryId, id);
    assert.ok(rows[2].repositoryId);
    assert.notEqual(rows[1].repositoryId, rows[2].repositoryId);
    assert.ok(!rows[0].repositoryId);
    const otherStarts = (c) =>
      c.nodes.filter((n) => n.type === 'START' && n.id !== start.id).map((n) => [n.id, n.start]);
    assert.deepEqual(otherStarts(draft), otherStarts(graph.draft.canvas));
    await page.reload();
    await panel();
    assert.equal(await selectors.nth(1).inputValue(), id);
    assert.equal(
      (
        await api('GET', '/projects/' + project + '/git-sources/' + source + '/repositories')
      ).items.filter((r) => r.projectRepositoryId).length,
      2,
    );
    assert.deepEqual(failures, []);
    console.log(
      'Git source picker: cancel, exact source row, append, save, reopen and preserve other starts passed',
    );
  } finally {
    await browser.close();
  }
}
main().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
