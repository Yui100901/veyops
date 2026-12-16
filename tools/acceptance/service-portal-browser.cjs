// Run after npm run build with Playwright Core and a local Chromium installation.
const assert = require('node:assert/strict');
const { randomBytes } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

function section(page, name) {
  return page.locator('section').filter({ has: page.getByRole('heading', { name, exact: true }) });
}

async function main() {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-service-portal-'));
  const initialPassword = randomBytes(24).toString('hex');
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(directory, 'portal.db'),
    DATA_DIR: directory,
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: initialPassword,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  });
  require('reflect-metadata');
  const { Test } = require('@nestjs/testing');
  const { AppModule } = require('../../apps/api/dist/app.module');
  const { configureApp } = require('../../apps/api/dist/bootstrap');
  let app, browser;
  try {
    const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
    app = module.createNestApplication({ logger: false });
    configureApp(app);
    app.useStaticAssets(resolve(__dirname, '../../apps/web/dist'));
    await app.listen(0, '127.0.0.1');
    const baseURL = await app.getUrl();
    browser = await chromium.launch({
      executablePath: process.env.BROWSER_EXECUTABLE_PATH,
      channel: process.env.BROWSER_CHANNEL || 'chrome',
      headless: true,
    });
    const admin = await browser.newContext({
      baseURL,
      permissions: ['clipboard-read', 'clipboard-write'],
    });
    async function request(ctx, method, path, data) {
      const res = await ctx.request.fetch('/api/v1' + path, { method, data });
      assert(res.ok(), method + ' ' + path + ' ' + res.status() + ' ' + (await res.text()));
      return res.status() === 204 ? null : (await res.json()).data;
    }
    const write = (method, path, data) => request(admin, method, path, data);
    await write('POST', '/auth/login', { username: 'root', password: initialPassword });
    await write('POST', '/auth/change-password', {
      currentPassword: initialPassword,
      newPassword: password,
    });
    await write('POST', '/auth/login', { username: 'root', password });
    const projectA = await write('POST', '/projects', {
      name: 'A 商城',
      slug: 'fixture-a',
      tags: ['业务'],
    });
    const projectB = await write('POST', '/projects', {
      name: 'B 支付',
      slug: 'fixture-b',
      tags: ['财务'],
    });
    const url = baseURL + '/fixture-business-entry';
    const add = (project, name, slug, addresses = []) =>
      write('POST', '/projects/' + project.id + '/services', { name, slug, addresses });
    const service = await add(projectA, '后台', 'backoffice', [
      { name: '内网入口', url: url + '/admin' },
      { name: 'API 文档', url: url + '/docs' },
    ]);
    await add(projectA, '无地址服务', 'no-address');
    await add(projectB, '后台', 'backoffice', [{ name: '支付控制台', url: url + '/payment' }]);
    for (let i = 1; i <= 11; i++) await add(projectB, '辅助服务 ' + i, 'side-' + i);
    await write('POST', '/users', {
      username: 'portal-reader',
      role: 'VIEWER',
      password: initialPassword,
    });

    for (const { id } of service.addresses) {
      await write('PATCH', '/service-addresses/' + id + '/probe', {
        enabled: true,
        expectedRevision: 0,
        serverId: null,
        intervalSeconds: 60,
        failureThreshold: 3,
        certificateWarningDays: 30,
      });
    }
    const page = await admin.newPage();
    page.setDefaultTimeout(8000);
    const network = [];
    page.on('request', (r) => {
      const path = new URL(r.url()).pathname;
      if (path.startsWith('/api/v1/')) network.push(path.slice(7));
    });
    await page.goto('/');
    const favorites = section(page, '常用服务'),
      catalog = section(page, '可访问服务');
    const card = (within, project, name) =>
      within.getByRole('article', { name, exact: true }).filter({ hasText: project });
    await page.getByRole('heading', { name: '最近部署' }).waitFor();
    const first = card(catalog, 'A 商城', '后台');
    await first.getByRole('link', { name: '后台', exact: true }).waitFor();
    assert.equal(
      await first.getByRole('link', { name: '后台', exact: true }).getAttribute('href'),
      url + '/admin',
    );
    assert.equal(await card(catalog, 'A 商城', '无地址服务').getByRole('link').count(), 0);
    await first.getByRole('button', { name: /内网入口，探测状态/ }).waitFor();
    assert.deepEqual(await first.locator('.project-access-url').allTextContents(), [
      url + '/admin',
      url + '/docs',
    ]);
    await first.getByRole('button', { name: /API 文档，探测状态/ }).waitFor();
    await first.getByRole('button', { name: '复制「API 文档」的地址' }).click();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), url + '/docs');
    await first.getByRole('button', { name: '收藏「后台」', exact: true }).click();
    await card(favorites, 'A 商城', '后台').waitFor();
    await page.reload();
    await card(favorites, 'A 商城', '后台').waitFor();

    const next = catalog.getByRole('button', { name: '下一页' });
    await next.click();
    await catalog.getByText('第 2 / 2 页').waitFor();
    assert.equal(await catalog.getByRole('article').count(), 2);
    await catalog.getByRole('button', { name: /筛选项目/ }).click();
    await page.getByRole('dialog').getByRole('button', { name: 'B 支付', exact: true }).click();
    await card(catalog, 'B 支付', '后台').waitFor();
    assert.equal(await catalog.getByText('A 商城', { exact: true }).count(), 0);
    await catalog.getByRole('button', { name: '清除筛选' }).click();
    // Keep the real filtered request pending. Old cards must disappear at the same
    // time the new filter is selected, even when the previous page included the same service.
    const tagRequest = (url) =>
      url.pathname === '/api/v1/service-portal' && url.searchParams.get('tag') === '业务';
    let sendFilteredRequest;
    const gate = new Promise((resolve) => {
      sendFilteredRequest = resolve;
    });
    await page.route(tagRequest, async (route) => {
      await gate;
      await route.continue();
    });
    const tagResponse = page.waitForResponse((res) => tagRequest(new URL(res.url())) && res.ok());
    await catalog.getByRole('button', { name: /筛选标签/ }).click();
    try {
      const started = page.waitForRequest((req) => tagRequest(new URL(req.url())));
      await page.getByRole('dialog').getByRole('button', { name: '业务', exact: true }).click();
      await started;
      await catalog.getByRole('status').filter({ hasText: '正在加载服务' }).waitFor();
      assert.equal(await catalog.getByRole('article').count(), 0);
    } finally {
      sendFilteredRequest();
    }
    await tagResponse;
    await catalog.getByRole('article', { name: '无地址服务' }).waitFor();
    await first.waitFor();
    assert.equal(await catalog.getByRole('article').count(), 2);
    await page.unroute(tagRequest);
    await catalog.getByRole('button', { name: '清除筛选' }).click();
    await catalog.getByRole('searchbox', { name: '服务搜索' }).fill('API 文档');
    const searchResponse = page.waitForResponse((res) => {
      const url = new URL(res.url());
      return (
        url.pathname === '/api/v1/service-portal' &&
        url.searchParams.get('q') === 'API 文档' &&
        res.ok()
      );
    });
    await catalog.getByRole('button', { name: '搜索', exact: true }).click();
    await searchResponse;
    await first.waitFor();
    await catalog.getByText('无地址服务', { exact: true }).waitFor({ state: 'detached' });
    assert.equal(await catalog.getByRole('article').count(), 1);
    assert(
      !network.some(
        (path) =>
          path.startsWith('/delivery-flows') ||
          path.startsWith('/projects/') ||
          path.startsWith('/service-addresses/'),
      ),
    );
    const viewer = await browser.newContext({ baseURL });
    await request(viewer, 'POST', '/auth/login', {
      username: 'portal-reader',
      password: initialPassword,
    });
    await request(viewer, 'POST', '/auth/change-password', {
      currentPassword: initialPassword,
      newPassword: password,
    });
    await request(viewer, 'POST', '/auth/login', { username: 'portal-reader', password });
    const read = await viewer.newPage();
    await read.goto('/');
    await section(read, '常用服务')
      .getByText(/还没有常用服务/)
      .waitFor();
    const single = card(section(read, '可访问服务'), 'B 支付', '后台');
    const popup = read.waitForEvent('popup');
    await single.getByRole('link', { name: '后台', exact: true }).click();
    const opened = await popup;
    await opened.waitForURL(url + '/payment');
    await viewer.close();

    await write('PATCH', '/projects/' + projectA.id + '/services/' + service.id, {
      expectedRevision: service.revision,
      name: '经营后台',
      addresses: [...service.addresses].reverse().map(({ id, name, url }) => ({ id, name, url })),
    });
    await page.reload();
    const renamed = card(favorites, 'A 商城', '经营后台').getByRole('link', {
      name: '经营后台',
      exact: true,
    });
    await renamed.waitFor();
    assert.equal(await renamed.getAttribute('href'), url + '/docs');
    await write('DELETE', '/projects/' + projectA.id + '/services/' + service.id);
    await page.reload();
    await favorites.getByText(/还没有常用服务/).waitFor();
    assert.equal(await catalog.getByRole('article', { name: '经营后台', exact: true }).count(), 0);
    console.log(
      'PASS: authenticated homepage and ops overview, bounded catalog, scoped favorites, project/tag/search filters, one-click links, secondary copy and probe badges, live rename/reorder and archival.',
    );
  } finally {
    await browser?.close();
    await app?.close();
    await rm(directory, { recursive: true, force: true });
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
