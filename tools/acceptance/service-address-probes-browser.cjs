// Run against the built API and Web. Set PROBE_BROWSER_HOST to a local, non-loopback IPv4
// address where the fixture can listen, and BROWSER_EXECUTABLE_PATH when testing system Chromium.
// Set PROBE_BROWSER_OFFLINE=1 to simulate HTTP observations on loopback-only test runners.
const assert = require('node:assert/strict');
const { createServer } = require('node:http');
const { randomBytes } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { networkInterfaces, tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

async function run() {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-address-browser-'));
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(directory, 'app.db'),
    DATA_DIR: directory,
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  });
  require('reflect-metadata');
  const { Test } = require('@nestjs/testing');
  const { AppModule } = require('../../apps/api/dist/app.module');
  const { configureApp } = require('../../apps/api/dist/bootstrap');
  const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
  const {
    AddressProbeScheduler,
  } = require('../../apps/api/dist/modules/address-probes/address-probe-scheduler.service');
  let hits = 0;
  let status = 200;
  const endpoint = createServer((request, response) => {
    hits++;
    response.writeHead(request.url === '/web' ? status : 200).end();
  });
  let app, browser, page;
  try {
    const offline = process.env.PROBE_BROWSER_OFFLINE === '1';
    const builder = Test.createTestingModule({ imports: [AppModule] });
    let origin;
    if (offline) {
      origin = 'http://fixture.invalid:8080';
      const {
        AddressProbeTransport,
      } = require('../../apps/api/dist/modules/address-probes/address-probe-transport.service');
      builder.overrideProvider(AddressProbeTransport).useValue({
        async check(job) {
          assert.equal(new URL(job.url).origin, origin);
          hits++;
          const httpStatus = job.url === origin + '/web' ? status : 200;
          return {
            status: httpStatus === 200 ? 'UP' : 'DOWN',
            category: httpStatus === 200 ? 'OK' : 'HTTP',
            httpStatus,
            latencyMs: 3,
            certExpiresAt: null,
          };
        },
      });
    } else {
      const host =
        process.env.PROBE_BROWSER_HOST ||
        Object.values(networkInterfaces())
          .flat()
          .find((entry) => entry && !entry.internal && entry.family === 'IPv4')?.address;
      assert.ok(host, 'PROBE_BROWSER_HOST must be a local, non-loopback IPv4 address');
      await new Promise((ok, fail) => endpoint.once('error', fail).listen(0, host, ok));
      origin = 'http://' + host + ':' + endpoint.address().port;
    }
    const module = await builder.compile();
    app = module.createNestApplication({ logger: false });
    configureApp(app);
    app.useStaticAssets(resolve(__dirname, '../../apps/web/dist'));
    await app.listen(0, '127.0.0.1');
    const base = await app.getUrl();
    const db = app.get(DatabaseService).db;
    const scheduler = app.get(AddressProbeScheduler);
    browser = await chromium.launch({
      executablePath: process.env.BROWSER_EXECUTABLE_PATH,
      channel: process.env.BROWSER_EXECUTABLE_PATH
        ? undefined
        : process.env.BROWSER_CHANNEL || 'chrome',
      args: ['--no-sandbox', '--disable-background-networking'],
    });
    const admin = await browser.newContext({ baseURL: base });
    async function request(ctx, method, route, data) {
      const res = await ctx.request.fetch('/api/v1' + route, { method, data });
      assert.ok(res.ok(), method + ' ' + route + ' ' + res.status() + ' ' + (await res.text()));
      return (await res.json()).data;
    }
    async function login(ctx, name, bootstrap) {
      const rotated = randomBytes(24).toString('hex');
      await request(ctx, 'POST', '/auth/login', { username: name, password: bootstrap });
      await request(ctx, 'POST', '/auth/change-password', {
        currentPassword: bootstrap,
        newPassword: rotated,
      });
      await request(ctx, 'POST', '/auth/login', { username: name, password: rotated });
    }
    await login(admin, 'root', password);
    const project = await request(admin, 'POST', '/projects', {
      name: '地址验收',
      slug: 'probe-check',
    });
    const service = await request(admin, 'POST', '/projects/' + project.id + '/services', {
      name: '网站',
      slug: 'website',
      addresses: [
        { name: '主入口', url: origin + '/web' },
        { name: '文档', url: origin + '/docs' },
      ],
    });
    const [web, docs] = service.addresses;
    const path = '/projects/' + project.id + '/services?serviceId=' + service.id;
    const probePath = '/service-addresses/' + web.id + '/probe';
    const errorKeys = [];
    page = await admin.newPage();
    page.setDefaultTimeout(7000);
    page.on('pageerror', (error) => errorKeys.push(error.message));
    await page.goto('/#' + path);
    const mainSettings = page.getByRole('button', { name: '主入口，探测设置', exact: true });
    const docsSettings = page.getByRole('button', { name: '文档，探测设置', exact: true });
    await mainSettings.waitFor();
    assert.equal(
      await page.locator('.project-address-tools .project-access-copy + button').count(),
      2,
    );
    assert.equal(await page.getByRole('button', { name: /，探测设置$/ }).count(), 2);
    await mainSettings.click();
    let dialog = page.getByRole('dialog', { name: '主入口 · 地址探测' });
    await dialog.getByLabel('启用周期探测').check();
    await dialog.getByLabel('连续失败通知次数').fill('1');
    const saved = page.waitForResponse(
      (r) => r.url().endsWith(probePath) && r.request().method() === 'PATCH',
    );
    await dialog.getByRole('button', { name: '保存探测设置' }).click();
    assert.equal((await saved).status(), 200);
    await dialog.getByText(/探测设置已保存/).waitFor();
    await dialog.getByRole('button', { name: '关闭' }).click();
    await docsSettings.click();
    const docsDialog = page.getByRole('dialog', { name: '文档 · 地址探测' });
    await docsDialog.getByText(origin + '/docs', { exact: true }).waitFor();
    assert.equal(await docsDialog.getByLabel('启用周期探测').isChecked(), false);
    assert.equal(await docsDialog.getByLabel('连续失败通知次数').inputValue(), '3');
    await docsDialog.getByRole('button', { name: '关闭' }).click();
    const config = {
      enabled: true,
      expectedRevision: 0,
      serverId: null,
      intervalSeconds: 300,
      failureThreshold: 1,
      certificateWarningDays: 30,
    };
    await request(admin, 'PATCH', '/service-addresses/' + docs.id + '/probe', config);
    await scheduler.tick();
    assert.equal(hits, 2);
    status = 502;
    await db
      .updateTable('address_probes')
      .set({ next_at: 0 })
      .where('address_id', '=', web.id)
      .execute();
    await scheduler.tick();
    assert.equal(hits, 3);
    await page.reload();
    await page.getByRole('button', { name: '文档，探测状态：可用' }).waitFor();
    await page.getByRole('button', { name: '主入口，探测状态：异常' }).click();
    dialog = page.getByRole('dialog');
    await dialog.getByText('502', { exact: true }).waitFor();
    assert.equal(await dialog.getByRole('button', { name: '探测设置', exact: true }).count(), 0);
    await dialog.getByText('最近成功', { exact: true }).waitFor();
    assert.equal(await dialog.getByText('证书有效期至').count(), 0);
    await dialog.getByRole('button', { name: '历史记录', exact: true }).click();
    const history = dialog.getByRole('region', { name: '探测记录' });
    await history.locator('details').nth(1).waitFor();
    await history.locator('details').first().locator('summary').click();
    await history.getByText('502', { exact: true }).waitFor();
    const viewer = await browser.newContext({ baseURL: base });
    const viewerPassword = randomBytes(24).toString('hex');
    await request(admin, 'POST', '/users', {
      username: 'probe-viewer',
      role: 'VIEWER',
      password: viewerPassword,
    });
    await login(viewer, 'probe-viewer', viewerPassword);
    const view = await viewer.newPage();
    await view.goto('/#' + path + '&probe=' + web.id);
    const detail = view.getByRole('dialog', { name: '主入口 · 地址探测' });
    await detail.getByText('502', { exact: true }).waitFor();
    assert.equal(await detail.getByRole('button', { name: '探测设置', exact: true }).count(), 0);
    await detail.getByRole('button', { name: '关闭' }).click();
    assert(await view.getByRole('button', { name: '主入口，探测设置' }).isDisabled());
    await dialog.getByRole('button', { name: '关闭' }).click();
    await page.getByRole('button', { name: '编辑服务 网站' }).click();
    const editor = page.getByRole('heading', { name: '编辑服务', exact: true });
    await mainSettings.click();
    const settings = page.getByRole('dialog', { name: '主入口 · 地址探测' });
    assert.equal(await settings.getByRole('button', { name: '探测设置', exact: true }).count(), 0);
    await settings.getByLabel('检查间隔（秒）').fill('400');
    await request(admin, 'PATCH', probePath, {
      ...config,
      expectedRevision: 1,
      intervalSeconds: 600,
    });
    const conflict = page.waitForResponse(
      (r) => r.url().endsWith(probePath) && r.request().method() === 'PATCH',
    );
    await settings.getByRole('button', { name: '保存探测设置' }).click();
    assert.equal((await conflict).status(), 409);
    await settings.getByRole('button', { name: '载入最新设置' }).click();
    await page.waitForFunction(() =>
      Array.from(document.querySelectorAll('input[type=number]')).some(
        (field) => field.value === '600',
      ),
    );
    assert.equal(await settings.getByLabel('检查间隔（秒）').inputValue(), '600');
    await settings.getByLabel('检查间隔（秒）').fill('0');
    await settings.getByLabel('启用周期探测').uncheck();
    await settings.getByRole('button', { name: '保存探测设置' }).click();
    await settings.getByText(/已暂停周期探测/).waitFor();
    await settings.getByRole('button', { name: '关闭' }).click();
    assert.equal(await editor.isVisible(), true);
    const disabled = await request(admin, 'GET', probePath);
    assert.equal(disabled.enabled, false);
    assert.equal(disabled.intervalSeconds, 600);
    await page.getByRole('button', { name: '主入口，探测状态：未启用' }).waitFor();
    assert.equal(
      (await request(admin, 'GET', '/service-addresses/' + docs.id + '/probe')).enabled,
      true,
    );
    await page
      .locator('[data-address-field="url"]')
      .first()
      .fill(origin + '/other');
    assert(await mainSettings.isDisabled());
    assert(await docsSettings.isEnabled());
    await page.getByRole('button', { name: '文档，从不同位置诊断' }).click();
    await page.getByRole('dialog').getByText('选择诊断位置').waitFor();
    await page.getByRole('dialog').getByRole('button', { name: '关闭' }).click();
    assert.equal(hits, 3, 'page reads must not trigger extra HTTP checks');
    assert.deepEqual(errorKeys, []);
    console.log(
      'PASS Chromium/Nest/SQLite: enable manager probe, ' +
        (offline ? 'simulated HTTP observations' : 'two independent real HTTP endpoints') +
        ', 200→502 with prior success, immutable history, read-only notification deep link, shared reads, nested editor conflict and disable.',
    );
  } catch (error) {
    if (page)
      console.error(
        'Page at failure:',
        (
          await page
            .locator('body')
            .innerText()
            .catch(() => '')
        ).slice(-1500),
      );
    throw error;
  } finally {
    await browser?.close();
    await app?.close();
    if (endpoint.listening) await new Promise((ok) => endpoint.close(ok));
    await rm(directory, { recursive: true, force: true });
  }
}
run().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
