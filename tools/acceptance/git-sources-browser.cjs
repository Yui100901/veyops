const assert = require('node:assert/strict');
const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');
async function main() {
  const { origin, password, project, source, checkout } = JSON.parse(
    process.env.VEYOPS_GIT_SOURCE_FIXTURE,
  );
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
    const multi = await api('POST', '/projects', { name: 'Browser multi', slug: 'browser-multi' });
    const projectPath = '/projects/' + multi.id;
    const catalog = projectPath + '/git-sources/' + source + '/repositories';
    const { items } = await api('GET', catalog);
    const team = items.find((entry) => entry.fullPath === 'team/app');
    await page.goto('/#' + projectPath + '/repositories?panel=new');
    const search = page.getByRole('searchbox');
    await search.fill('team/');
    await page.getByRole('checkbox', { name: /team\/app/ }).check();
    await search.fill('other/');
    await page.getByRole('checkbox', { name: /other\/app/ }).check();
    // Introduce a second checkout identity after selection, while the first row is off screen.
    await api('POST', projectPath + '/repositories', {
      name: 'anonymous checkout',
      cloneUrl: team.cloneUrl,
    });
    const chosen = await api('POST', projectPath + '/repositories', {
      name: 'deploy checkout',
      cloneUrl: team.cloneUrl,
      credentialId: checkout,
    });
    const submit = page.getByRole('button', { name: '加入项目（2）', exact: true });
    const conflict = page.waitForResponse(
      (r) => r.request().method() === 'POST' && r.url().endsWith(catalog),
    );
    await submit.click();
    assert.equal((await conflict).status(), 409);
    const disambiguate = page.getByRole('combobox', { name: /team\/app 有多个相同地址/ });
    await disambiguate.selectOption(chosen.id);
    await submit.click();
    await page.waitForURL((url) => url.hash === '#' + projectPath + '/repositories');
    await page.locator('.project-resources .resource-list').waitFor();
    const bound = (await api('GET', catalog)).items;
    assert.equal(
      bound.find((row) => row.remoteId === team.remoteId).projectRepositoryId,
      chosen.id,
    );
    assert.equal(bound.filter((row) => row.projectRepositoryId).length, 2);
    assert.equal((await api('GET', projectPath)).repositories.length, 3);
    await page.goto('/#' + path + '?pane=draft&node=' + start.id);
    const button = (name) => page.getByRole('button', { name, exact: true });
    async function panel() {
      const add = button('从其他仓库添加').first();
      const node = page
        .locator('button.graph-node[data-node-type="START"]')
        .filter({ hasText: start.name })
        .first();
      await add.or(node).first().waitFor();
      if (!(await add.isVisible())) await node.click();
      await add.waitFor();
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
    const pinned = await api('GET', path);
    const pinnedRows = pinned.draft.canvas.nodes.find((n) => n.id === start.id).start.sources;
    const pin = { kind: 'TAG', value: 'v1.2.3' };
    pinnedRows[1].ref = pin;
    pinnedRows[2].ref = { kind: 'BRANCH', value: 'release/test' };
    await api('PUT', path + '/draft', {
      expectedRevision: pinned.revision,
      definition: pinned.draft,
    });
    await page.reload();
    await panel();
    await button('从其他仓库添加').nth(1).click();
    dialog = page.getByRole('dialog');
    await dialog.getByRole('radio').first().check();
    await dialog.getByRole('button', { name: '加入项目并选用', exact: true }).click();
    await dialog.waitFor({ state: 'hidden' });
    await selectors.nth(2).selectOption('');
    const savedPins = page.waitForResponse(
      (r) => r.request().method() === 'PUT' && r.url().endsWith('/execution-graph/draft'),
    );
    await button('保存草稿').click();
    assert.ok((await savedPins).ok());
    const after = (await api('GET', path)).draft.canvas;
    const afterRows = after.nodes.find((n) => n.id === start.id).start.sources;
    assert.deepEqual(afterRows[1], { ...rows[1], ref: pin });
    assert.ok(!afterRows[2].ref && !afterRows[2].repositoryId);
    assert.deepEqual(afterRows[0], rows[0]);
    assert.deepEqual(otherStarts(after), otherStarts(draft));
    assert.deepEqual(failures, []);
    console.log(
      'Git source picker: multi-select, conflict recovery, row assignment, cancellation, append and version pin preservation passed',
    );
  } finally {
    await browser.close();
  }
}
main().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
