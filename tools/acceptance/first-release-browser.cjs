// Run after npm run build. PLAYWRIGHT_CORE_PATH can point to an existing playwright-core install.
const assert = require('node:assert/strict');
const { randomBytes } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { join } = require('node:path');
const { tmpdir } = require('node:os');
const { chromium } = require(process.env.PLAYWRIGHT_CORE_PATH || 'playwright-core');

async function main() {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-first-release-'));
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(dir, 'app.db'),
    DATA_DIR: dir,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    WORKER_ENABLED: 'false',
  });
  const { createApp } = require('../../apps/api/dist/bootstrap.js');
  const app = await createApp();
  let browser, page;
  try {
    await app.listen(0, '127.0.0.1');
    const origin = await app.getUrl();
    browser = await chromium.launch({
      channel: process.env.VEYOPS_BROWSER_CHANNEL || 'chrome',
      headless: true,
    });
    const context = await browser.newContext({
      baseURL: origin,
      viewport: { width: 1440, height: 1000 },
    });
    const request = async (method, path, body) => {
      const response = await context.request.fetch('/api/v1' + path, { method, data: body });
      assert(response.ok(), method + ' ' + path + ' ' + response.status());
      return (await response.json()).data;
    };
    const user = await request('POST', '/auth/login', { username: 'root', password });
    if (user.passwordChangeRecommended) await request('POST', '/auth/dismiss-password-reminder');
    const project = await request('POST', '/projects', {
      name: '首发验收',
      slug: 'first-release-browser',
      repositories: [{ name: '源码仓库', cloneUrl: 'https://git.example.invalid/web.git' }],
      services: [{ name: '站点', slug: 'site' }],
      artifactDefinitions: [
        {
          name: '站点目录',
          slug: 'site-dist',
          kind: 'DIRECTORY',
          relativePath: 'dist',
          serviceSlugs: ['site'],
        },
      ],
    });
    const graph = '/projects/' + project.id + '/execution-graph';
    page = await context.newPage();
    page.on('pageerror', (e) => console.error('Browser error:', e.message));
    const draft = origin + '/#' + graph + '?pane=draft';
    await page.goto(draft);
    const setup = page
      .locator('details')
      .filter({ has: page.locator('summary', { hasText: '首发配置' }) });
    await setup.getByRole('option', { name: /站点目录/ }).waitFor({ state: 'attached' });
    for (const name of ['项目仓库', '关联服务', '主产物'])
      assert(await setup.getByRole('combobox', { name: new RegExp('^' + name) }).inputValue());
    await setup
      .getByLabel('构建命令', { exact: true })
      .fill('mkdir -p dist && cp web/index.html dist/');
    await setup
      .getByLabel('部署命令', { exact: true })
      .fill('test -d "$VEYOPS_ARTIFACT_SITE_DIST"');
    await Promise.all([
      page.waitForResponse((r) => r.url().endsWith('/draft/first-release') && r.status() === 201),
      setup.getByRole('button', { name: '保存首发配置到草稿' }).click(),
    ]);
    await page.reload();
    const data = await request('GET', graph);
    assert(!data.firstReleaseAvailable);
    const paths = data.draft.flows;
    for (const [index, flow] of paths.entries()) {
      const node = flow.nodes.find((n) => n.type === 'START');
      assert.equal(Boolean(node.start.sources?.[0].repositoryId), index !== 2);
      assert.equal(Boolean(node.start.release?.serviceId), index !== 1);
    }
    const build = paths.find((f) => f.name === '仅构建');
    const delivery = paths.find((f) => f.name === '构建并部署');
    const deploy = paths.find((f) => f.name === '仅部署');
    await page.goto(draft + '&node=' + build.id + '&flow=' + build.id);
    const remove = page.getByRole('button', { name: '移除源码 源码仓库' });
    if (!(await remove.isVisible())) {
      const detail = page.getByRole('button', { name: '查看详情', exact: true });
      if (await detail.isVisible()) await detail.click();
    }
    await remove.click();
    const save = page.getByRole('button', { name: '保存草稿', exact: true });
    await Promise.all([
      page.waitForResponse(
        (r) => r.request().method() === 'PUT' && r.url().endsWith('/draft') && r.ok(),
      ),
      save.click(),
    ]);
    await page.reload();
    await page.goto(draft + '&node=' + deploy.id + '&flow=' + deploy.id);
    const mode = page.getByLabel('执行服务器', { exact: true });
    await mode.selectOption('FIXED');
    await Promise.all([
      page.waitForResponse(
        (r) => r.request().method() === 'PUT' && r.url().endsWith('/draft') && r.ok(),
      ),
      save.click(),
    ]);
    await page.reload();
    assert.equal(await mode.inputValue(), 'FIXED');
    const final = await request('GET', graph);
    const starts = final.draft.canvas.nodes.filter((n) => n.type === 'START');
    assert.deepEqual(starts.find((n) => n.id === build.id).start.sources, []);
    assert.deepEqual(starts.find((n) => n.id === deploy.id).start.execution, { serverIds: [] });
    assert(starts.find((n) => n.id === delivery.id).start.sources[0].repositoryId);
    assert(!starts.find((n) => n.id === delivery.id).start.execution);
    assert.equal(
      final.draft.canvas.nodes.find((n) => n.operation === 'BUILD').build.buildCommand,
      'mkdir -p dist && cp web/index.html dist/',
    );
    console.log(
      'PASS first-release preselection, three linked entries, independent build/deploy edits and reload',
    );
  } catch (error) {
    if (page)
      console.error('Page:', page.url(), (await page.locator('body').innerText()).slice(0, 3000));
    throw error;
  } finally {
    await browser?.close();
    await app.close();
    await rm(dir, { recursive: true, force: true });
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
