// Run against built API and web bundles. Use an isolated SSH fixture and one transient HTTP fault.
const assert = require('node:assert/strict');
const { randomBytes, randomUUID } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

const mount = '/work data';
const imageId = 'sha256:' + 'a'.repeat(64);
const sample = `@boot
529debe2-772f-48f2-aa02-c1434ab58c97
@uptime
1500 100
@cpu
cpu 10 0 5 20 0 0 0 0
@load
0 0 0
@memory
MemTotal: 1000 kB
MemAvailable: 500 kB
SwapTotal: 0 kB
SwapFree: 0 kB
@disk
/dev/root 1000 200 800 20% /
/dev/data 1000 950 50 95% /work data
@mounts
10 8:0 / rw
20 8:1 /work\\040data rw
@net
lo: 120 0 0 0 0 0 0 0 120 0
@index
lo 1`;

async function main() {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-mount-browser-'));
  const initialPassword = randomBytes(24).toString('hex');
  const password = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(directory, 'capacity.db'),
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
  const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
  const { SshService } = require('../../apps/api/dist/infrastructure/ssh/ssh.service');
  const { linuxMonitorCommand } = require('../../apps/api/dist/modules/monitoring/linux-sample');
  let app, browser;
  let scans = 0;
  let dockerReads = 0;
  const ssh = {
    async withDocker() {
      dockerReads++;
      return { info: { DockerRootDir: '/work data/docker', Driver: 'overlay2' } };
    },
    async execute(target, command, options) {
      if (command === linuxMonitorCommand) {
        options.onData(sample, 'stdout');
        return { exitCode: 0 };
      }
      assert(command.startsWith('exec python3'));
      scans++;
      if (scans === 2) throw new Error('fixture server disconnected');
      const raw = {
        used: 16384,
        possibleReflinks: false,
        rows: [
          { image: imageId, bytes: 4096, size: 4096, ok: true, single: false },
          { image: '*', bytes: 4096, size: 4096, ok: true, single: false },
        ],
        images: [{ id: imageId, tags: ['sample:build'], logical: 8192 }],
        notes: [],
      };
      if (options.stdin === 'null') {
        raw.rows = [];
        raw.images = [];
      }
      return { exitCode: 0, stdout: JSON.stringify(raw) };
    },
  };
  try {
    const module = await Test.createTestingModule({ imports: [AppModule] })
      .overrideProvider(SshService)
      .useValue(ssh)
      .compile();
    app = module.createNestApplication({ logger: false });
    configureApp(app);
    app.useStaticAssets(resolve(__dirname, '../../apps/web/dist'));
    await app.listen(0, '127.0.0.1');
    const baseURL = await app.getUrl();
    browser = await chromium.launch({
      channel: process.env.BROWSER_CHANNEL || 'chrome',
      executablePath: process.env.BROWSER_EXECUTABLE_PATH,
      headless: true,
    });
    const admin = await browser.newContext({ baseURL });
    async function call(ctx, method, path, data) {
      const response = await ctx.request.fetch('/api/v1' + path, { method, data });
      assert(
        response.ok(),
        method + ' ' + path + ' ' + response.status() + ' ' + (await response.text()),
      );
      return (await response.json()).data;
    }
    async function signIn(ctx, username) {
      await call(ctx, 'POST', '/auth/login', { username, password: initialPassword });
      await call(ctx, 'POST', '/auth/change-password', {
        currentPassword: initialPassword,
        newPassword: password,
      });
      await call(ctx, 'POST', '/auth/login', { username, password });
    }
    await signIn(admin, 'root');
    for (const role of ['OPERATOR', 'VIEWER']) {
      await call(admin, 'POST', '/users', {
        username: role.toLowerCase(),
        role,
        password: initialPassword,
      });
    }
    const { id: credentialId } = await call(admin, 'POST', '/credentials', {
      name: 'fixture',
      type: 'SSH_PASSWORD',
      secret: { password: randomUUID() },
    });
    const db = app.get(DatabaseService).db;
    const serverId = randomUUID();
    await db
      .insertInto('servers')
      .values({
        id: serverId,
        name: '构建宿主机',
        host: 'fixture.invalid',
        username: 'ops',
        host_key_fingerprint: 'SHA256:' + randomBytes(32).toString('base64').replace(/=+$/, ''),
        credential_id: credentialId,
        created_at: 1,
        updated_at: 1,
      })
      .execute();
    const base = '/monitoring/servers/' + serverId;
    await call(admin, 'PATCH', '/monitoring/settings', { enabled: true });
    await call(admin, 'POST', base + '/refresh');
    const ops = await browser.newContext({ baseURL, viewport: { width: 390, height: 844 } });
    await signIn(ops, 'operator');
    const page = await ops.newPage();
    page.setDefaultTimeout(7500);
    const errors = [];
    page.on('pageerror', (e) => errors.push(e.message));
    await page.goto('/#/servers?serverId=' + serverId);
    const nav = page.getByRole('navigation', { name: '服务器详情' });
    await nav.getByRole('button', { name: '磁盘空间' }).click();
    const capacity = page.getByRole('region', { name: '挂载点容量' });
    const table = capacity.getByRole('table');
    const data = table.getByRole('row').filter({ hasText: mount });
    await data.getByText('样本不足').waitFor();
    assert.equal(await table.getByRole('row').count(), 3);
    assert.equal(
      await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
      true,
    );
    await capacity.getByRole('button', { name: '预警设置' }).click();
    const settings = page.getByRole('dialog', { name: '磁盘预警设置' });
    await settings.getByLabel('连续采样次数').fill('1');
    await settings.getByLabel('使用率阈值（%）').fill('92');
    await settings.getByRole('button', { name: '保存' }).click();
    await capacity.getByText(/达到 92% 并持续 1/).waitFor();
    await db
      .updateTable('monitor_hosts')
      .set({ next_at: 0 })
      .where('server_id', '=', serverId)
      .execute();
    await call(admin, 'POST', base + '/refresh');
    await page.goto('/#/notifications');
    const alert = page.getByRole('listitem').filter({ hasText: '挂载点空间不足' });
    await alert.getByText(/构建宿主机.*work data/).waitFor();
    await alert.getByRole('link', { name: '查看挂载点' }).click();
    await data.getByText('空间不足').waitFor();
    assert.equal(await table.getByRole('row').count(), 2);
    assert.equal(new URLSearchParams(new URL(page.url()).hash.split('?')[1]).get('mount'), mount);
    await capacity.getByRole('button', { name: '刷新数据' }).click();
    assert.equal(scans, 0);
    const report = page.getByRole('dialog', { name: '占用归因 · ' + mount });
    const retry = report.getByRole('button', { name: '重新分析' });
    const requests = [];
    page.on('request', (request) => {
      const path = new URL(request.url()).pathname;
      if (request.method() === 'POST' && path.startsWith('/api/v1' + base + '/capacity/'))
        requests.push([path.split('/').pop(), request.postDataJSON()]);
    });
    await page.route(
      '**/capacity/directories',
      (route) => route.fulfill({ status: 503, json: { message: '目录暂不可用' } }),
      { times: 1 },
    );
    await data.getByRole('button', { name: '分析登记目录' }).click();
    await report.getByText('目录暂不可用').waitFor();
    await retry.click();
    await report.getByText(/归因完成/).waitFor();
    assert.equal(dockerReads, 0);
    assert.equal(await report.getByText(/Docker 镜像明细/).count(), 0);
    await page.keyboard.press('Escape');
    await data.getByRole('button', { name: '完整归因' }).click();
    await report.getByText(/部分归因/).waitFor();
    const totals = report.locator('dl > div');
    assert.match(await totals.filter({ hasText: '已归因' }).innerText(), /无法估算/);
    await retry.click();
    await report.getByText(/归因完成/).waitFor();
    assert.deepEqual(requests, [
      ['directories', { mount }],
      ['directories', { mount }],
      ['attribution', { mount }],
      ['attribution', { mount }],
    ]);
    assert.equal(dockerReads, 2);
    assert.match(await totals.filter({ hasText: '已归因' }).innerText(), /8 KiB/);
    assert.match(await totals.filter({ hasText: '未归因' }).innerText(), /8 KiB/);
    assert.match(await totals.filter({ hasText: '已核实可回收' }).innerText(), /无法估算/);
    await report.getByText(/Docker 镜像明细/).click();
    const href = await report.getByRole('link', { name: 'sample:build' }).getAttribute('href');
    assert.equal(new URLSearchParams(href.split('?')[1]).get('imageId'), imageId);
    await page.keyboard.press('Escape');
    await capacity.getByRole('button', { name: '显示全部挂载点' }).click();
    await page.reload();
    await table.getByRole('row').filter({ hasText: '/dev/root' }).waitFor();
    assert.equal(await table.getByRole('row').count(), 3);
    await nav.getByRole('button', { name: '资源监控' }).click();
    await page.getByLabel('磁盘挂载点').selectOption(mount);
    await page.getByRole('button', { name: '查看挂载点容量' }).click();
    await data.getByText('空间不足').waitFor();
    assert.equal(await table.getByRole('row').count(), 2);
    const viewer = await browser.newContext({ baseURL });
    await signIn(viewer, 'viewer');
    const read = await viewer.newPage();
    await read.goto(page.url());
    const summary = read.getByRole('region', { name: '挂载点容量' });
    await summary.getByText('空间不足').waitFor();
    assert.equal(
      await summary.getByRole('button', { name: /完整归因|分析登记目录|预警设置/ }).count(),
      0,
    );
    for (const [method, suffix, data] of [
      ['POST', '/directories', { mount }],
      ['POST', '/attribution', { mount }],
      ['PATCH', '', { usedPercent: 50, consecutiveSamples: 1 }],
    ]) {
      const denied = await viewer.request.fetch('/api/v1' + base + '/capacity' + suffix, {
        method,
        data,
      });
      assert.equal(denied.status(), 403);
    }
    assert.equal(scans, 3);
    assert.deepEqual(errors, []);
    console.log(
      'PASS Chromium/Nest/SQLite: mount thresholds, mobile table, targeted notification, scoped retries, image link, read-only viewer and denied writes.',
    );
  } finally {
    try {
      await browser?.close();
    } finally {
      try {
        await app?.close();
      } finally {
        await rm(directory, { recursive: true, force: true });
      }
    }
  }
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
