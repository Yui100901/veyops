// Isolated SQLite + native Go server. Build the Web bundle and cmd/veyops first.
// LAYOUT_CAPTURES is optional and receives just the selected, synthetic-data screenshots.
const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { randomBytes } = require('node:crypto');
const { once } = require('node:events');
const { mkdir, mkdtemp, rm } = require('node:fs/promises');
const { createServer } = require('node:net');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { setTimeout: sleep } = require('node:timers/promises');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');
const shots = process.env.LAYOUT_CAPTURES;
const secret = () => randomBytes(32).toString('hex');
const sizes = [
  [1280, 1],
  [1440, 1],
  [1920, 1],
  [1280, 1.25],
  [1440, 1.5],
  [568, 1],
  [390, 1],
];
async function listenPort() {
  const test = createServer().listen(0, '127.0.0.1');
  await once(test, 'listening');
  const { port } = test.address();
  test.close();
  return String(port);
}

async function seed(page, initial, check, resize) {
  const context = page.context();
  async function create(path, data) {
    const r = await context.request.post('/api/v1' + path, { data });
    assert(r.ok(), path + ' ' + r.status());
    if (r.status() !== 204) return (await r.json()).data;
  }
  // Exercise the boot page, sign-in and initial password-change form on the disposable account.
  const { promise: held, resolve: releaseBoot } = Promise.withResolvers();
  await page.route(
    '**/api/v1/auth/me',
    async (route) => {
      await held;
      await route.continue();
    },
    { times: 1 },
  );
  await page.goto('/');
  await page.locator('.boot-page .loading').waitFor();
  await resize(390);
  await check('boot');
  releaseBoot();
  await page.locator('input[name=username]').waitFor();
  await check('login');
  async function login(password) {
    await page.locator('input[name=username]').fill('root');
    await page.locator('input[name=password]').fill(password);
    await page.locator('.auth-submit').click();
  }
  await login(initial);
  const password = secret();
  await page.locator('input[name=currentPassword]').fill(initial);
  await page.locator('input[name=newPassword]').fill(password);
  await page.locator('input[name=confirmation]').fill(secret());
  await page.locator('.auth-submit').click();
  await page.getByRole('alert').waitFor();
  await check('change-password error');
  await page.locator('input[name=confirmation]').fill(password);
  await page.locator('.auth-submit').click();
  await login(password);
  await page.locator('main.main-content').waitFor();
  // The initial redirect updates the search key and must preserve exactly one working launcher.
  await page.waitForURL('**/#/overview');
  await page.getByLabel('展开 AI 助手').click();
  await page.locator('.agent-drawer').waitFor();
  await page.getByLabel('收起 AI 助手').click();
  const { id } = await create('/projects', {
    name: '订单中心 · 测试站点',
    slug: 'example-order',
    tags: ['站点', '内部验收'],
  });
  const project = '/projects/' + id;
  const service = await create(project + '/services', {
    name: '示例服务',
    slug: 'shop-api',
    addresses: [
      { name: '平台地址', url: 'https://example.invalid:8080/site/path?q=hello&lang=zh' },
      { name: '文档中心', url: 'https://example.invalid/' + 'preview'.repeat(15) },
    ],
  });
  await create(project + '/services', { name: '无地址服务', slug: 'shop-empty' });
  await create('/credentials', {
    name: '布局测试专用凭据',
    type: 'SSH_PASSWORD',
    secret: { password: secret() },
  });
  return [
    '/overview',
    '/projects',
    '/projects/new',
    ...[
      'configuration',
      'repositories',
      'repositories?panel=new',
      'services',
      'services?panel=new',
      ...['', '&panel=repositories', '&panel=external-jobs', '&panel=data-protection'].map(
        (panel) => 'services?serviceId=' + service.id + panel,
      ),
      'environment-sets',
      'environment-sets?panel=new',
      'artifacts',
      'artifacts?artifactForm=new',
      'delivery?tab=deployments',
      'delivery?tab=approvals',
      ...['draft', 'published', 'run', 'history'].map((p) => 'execution-graph?pane=' + p),
    ].map((s) => project + '/' + s),
    '/operations/commands',
    '/operations/tasks',
    '/operations/plans',
    '/operations/plans?new=plan',
    '/operations/schedules',
    '/tasks',
    '/tasks/missing',
    '/tasks/flows/' + id + '/missing',
    '/servers',
    '/servers?new=server',
    '/servers?new=group',
    '/images',
    '/images/registries',
    '/images/registries?new=registry',
    '/images/fleet',
    '/images/app-transfers',
    '/service-management',
    '/service-management/new',
    '/service-management/' + service.id,
    '/service-management/' + service.id + '/edit',
    '/service-management/' + service.id + '?panel=logs',
    '/service-management/' + service.id + '?panel=instances',
    '/credentials',
    '/audit',
    '/settings',
    '/settings/users',
    '/settings/git-sources',
    '/settings/smtp',
    '/settings/backups',
    '/notifications',
    '/account/notifications',
    '/account/password',
    '/artifacts',
    '/deployments',
  ];
}

async function audit(page, initial) {
  const session = await page.context().newCDPSession(page);
  const problems = new Set();
  const resize = async (px, scale = 1) => {
    // Browser zoom changes both the layout viewport (CSS pixels) and pixel ratio.
    await page.setViewportSize({ width: Math.floor(px / scale), height: Math.floor(900 / scale) });
    await session.send('Emulation.setDeviceMetricsOverride', {
      width: Math.floor(px / scale),
      height: Math.floor(900 / scale),
      deviceScaleFactor: scale,
      mobile: false,
    });
    await page.waitForFunction(
      ([width, ratio]) => innerWidth === width && devicePixelRatio === ratio,
      [Math.floor(px / scale), scale],
    );
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(() => done()))),
    );
  };
  async function check(label) {
    const failures = await page.evaluate(() => {
      const errors = [];
      if (document.documentElement.scrollWidth > window.innerWidth + 1)
        errors.push('document overflow');
      for (const el of document.querySelectorAll(
        'main section,main article,main .field,main .row-actions,main .panel-header,main .workbench-filterbar,main .operation-plan-list strong,main button,main a.button,dialog,.topbar,.agent-drawer,.resource-search-panel',
      )) {
        if (!el.clientWidth || !el.checkVisibility() || el.closest('.table-scroll')) continue;
        const style = getComputedStyle(el);
        if (
          el.scrollWidth > el.clientWidth + 2 &&
          !['auto', 'scroll'].includes(style.overflowX) &&
          style.textOverflow !== 'ellipsis'
        )
          errors.push(el.className || el.tagName);
      }
      return errors;
    });
    for (const problem of failures) problems.add(label + ' ' + problem);
  }
  async function capture(name, locator) {
    if (!shots) return;
    await locator.waitFor();
    const box = await locator.boundingBox();
    const clip = { ...box, height: Math.min(box.height, name === 'graph' ? 510 : 750) };
    await page.screenshot({
      path: join(shots, name + '.jpg'),
      type: 'jpeg',
      quality: 75,
      animations: 'disabled',
      clip,
    });
  }
  async function open(path) {
    await resize(1280);
    await page.goto('/?layout=' + encodeURIComponent(path) + '#' + path);
    await page.locator('main.main-content').waitFor();
    await page.locator('main .loading').first().waitFor({ state: 'hidden' });
    await page.waitForFunction(() => document.querySelector('main')?.innerText.trim().length > 0);
  }
  const paths = await seed(page, initial, check, resize);
  for (const path of paths) {
    await open(path);
    const label = path.replace(/[0-9a-f]{8}-[0-9a-f-]{27}/g, 'fixture');
    for (const [px, scale] of sizes) {
      await resize(px, scale);
      await check(label + ' ' + px + '@' + scale);
      if (px === 390) {
        if (path === '/operations/plans')
          await capture('plans', page.locator('.operation-plan-list > div').first());
        if (path === '/service-management/new')
          await capture('registration', page.locator('.monitor-workspace .panel').first());
        if (path.endsWith('/execution-graph?pane=draft'))
          await capture('graph', page.locator('.graph-pane-panel').first());
        if (path.endsWith('/services'))
          await capture('addresses', page.locator('.project-access-links').first());
      }
      if (px === 1280 && scale === 1) {
        if (path === '/images') await capture('images', page.locator('.image-source-controls'));
        if (path === '/service-management')
          await capture('filters', page.locator('.monitor-filters'));
      }
      if (px === 568 && path === '/servers?new=server') {
        const credential = page.locator('.credential-choice').first();
        await credential.locator('select').selectOption({ index: 1 });
        await capture('credential', credential);
      }
    }
    console.log('Checked', label);
  }
  // Fail just the list once, keeping the retry wired to the native server.
  const { promise: waiting, resolve: rejectList } = Promise.withResolvers();
  await page.route(
    '**/api/v1/credentials',
    async (route) => {
      await waiting;
      await route.fulfill({
        status: 503,
        json: { error: { message: '凭据列表暂时不可用 ' + 'retry-'.repeat(24) } },
      });
    },
    { times: 1 },
  );
  await page.goto('/#/credentials');
  await page.getByText('认证凭据', { exact: true }).waitFor();
  await page.locator('main .loading').waitFor();
  await check('loading');
  rejectList();
  await page.getByRole('alert').waitFor();
  await check('list error');
  await page.getByRole('button', { name: '重试' }).click();
  await page.getByText('布局测试专用凭据', { exact: true }).waitFor();
  await page.getByPlaceholder('搜索名称').fill('无结果');
  await page.getByText('没有符合筛选条件的凭据').waitFor();
  await check('filtered empty');
  await open('/credentials');
  await resize(390);
  const inline = page.locator('.inline-editor');
  for (const name of [/^创建凭据$/, /^管理$/, /^查看使用位置/]) {
    const button = page.getByRole('button', { name });
    await button.click();
    await inline.waitFor();
    await check('credentials ' + name);
    await inline.getByRole('button', { name: '返回' }).click();
    assert(await button.evaluate((el) => el === document.activeElement));
  }
  const dialog = page.getByRole('dialog');
  await page.getByRole('button', { name: /^删除凭据 / }).click();
  await dialog.waitFor();
  await check('delete confirmation');
  await page.keyboard.press('Escape');
  await dialog.waitFor({ state: 'hidden' });
  await open('/settings/users');
  await resize(390);
  await page.getByRole('button', { name: '新建用户' }).click();
  await dialog.waitFor();
  await check('create user');
  await page.keyboard.press('Escape');
  await open('/settings/git-sources');
  await resize(390);
  await page.getByRole('button', { name: '添加 Git 来源' }).click();
  await inline.waitFor();
  await check('create source');
  await open('/overview');
  await page.getByLabel('收起侧栏').click();
  await check('collapsed');
  await page.getByLabel('展开侧栏').click();
  await page.getByLabel('全局资源搜索').click();
  await page.getByLabel('搜索关键词').fill('订单');
  await page.locator('.resource-search-results a').first().waitFor();
  await resize(390);
  await check('search');
  await page.keyboard.press('Escape');
  await page.getByLabel('打开菜单').click();
  await page.locator('.sidebar.open').waitFor();
  await page.locator('.sidebar-backdrop').click({ position: { x: 350, y: 300 } });
  for (const path of ['/service-management', '/images', '/credentials']) {
    await open(path);
    await page.getByLabel('展开 AI 助手').click();
    await page.locator('.agent-drawer').waitFor();
    await page.getByLabel('发送给 AI 助手的消息').waitFor();
    for (const width of [1440, 1280, 390]) {
      await resize(width);
      await check(path + ' drawer ' + width);
    }
    await page.getByLabel('收起 AI 助手').click();
    assert(await page.getByLabel('展开 AI 助手').evaluate((el) => el === document.activeElement));
  }
  await open('/servers?new=server');
  await resize(390);
  await page.getByRole('button', { name: '新建凭据' }).click();
  await dialog.getByRole('combobox').selectOption('SSH_KEY');
  await dialog.getByRole('button', { name: '加密并保存' }).click();
  assert(await dialog.locator(':invalid').count());
  await check('credential dialog');
  await dialog.getByRole('button', { name: '取消' }).click();
  await open('/operations/schedules');
  await page.getByRole('button', { name: '新建定时任务' }).click();
  await resize(390);
  await check('create schedule');
  await open(paths.find((p) => p.endsWith('/execution-graph?pane=draft')));
  await resize(390);
  await page.getByRole('button', { name: '添加执行流', exact: true }).click();
  await dialog.waitFor();
  await check('template dialog');
  await dialog.getByRole('button', { name: '自定义', exact: true }).click();
  await dialog.locator('.loading').first().waitFor({ state: 'hidden' });
  await check('custom template dialog');
  await page.keyboard.press('Escape');
  await page.getByRole('button', { name: '添加触发规则' }).click();
  await page.getByRole('heading', { name: '添加触发规则' }).waitFor();
  await check('trigger editor');
  await resize(1280, 1.25);
  await check('trigger editor zoomed');
  assert.deepEqual([...problems], []);
  return paths.length;
}

async function main() {
  if (shots) await mkdir(shots, { recursive: true });
  const directory = await mkdtemp(join(tmpdir(), 'veyops-layout-'));
  const binary = resolve(process.env.VEYOPS_BINARY || './veyops');
  const env = {
    HOST: '127.0.0.1',
    PORT: await listenPort(),
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(directory, 'test.db'),
    DATA_DIR: directory,
    WEB_DIST: resolve(process.env.VEYOPS_WEB_DIST || 'apps/web/dist'),
    ADMIN_PASSWORD: secret(),
    ENCRYPTION_KEY: secret(),
    VEYOPS_AI_AGENT_ENABLED: 'false',
    COOKIE_SECURE: 'false',
  };
  let server, browser;
  try {
    execFileSync(binary, ['migrate'], { env, cwd: directory });
    server = spawn(binary, ['serve', '--standalone'], { env, cwd: directory, stdio: 'inherit' });
    const baseURL = 'http://127.0.0.1:' + env.PORT;
    browser = await chromium.launch({ executablePath: process.env.BROWSER_EXECUTABLE_PATH });
    const context = await browser.newContext({ baseURL, locale: 'zh-CN', reducedMotion: 'reduce' });
    await context.route('**/*', (route) =>
      new URL(route.request().url()).origin === baseURL ? route.continue() : route.abort(),
    );
    for (let i = 0; i < 100; i++) {
      if (
        await context.request.get('/api/v1/health').then(
          (r) => r.ok(),
          () => false,
        )
      )
        break;
      await sleep(50);
    }
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', (e) => errors.push(e.message));
    page.setDefaultTimeout(8000);
    const count = await audit(page, env.ADMIN_PASSWORD);
    assert.deepEqual(errors, []);
    console.log(count + ' screens × ' + sizes.length + ' sizes and interactive states passed');
  } finally {
    await browser?.close();
    if (server?.exitCode === null && !server.signalCode) {
      const stopped = once(server, 'exit');
      server.kill();
      await stopped;
    }
    await rm(directory, { recursive: true, force: true });
  }
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
