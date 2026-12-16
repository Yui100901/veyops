// Run after npm run build with Playwright Core and Chrome installed.
// The browser and database are real. Only SSH is replaced so the fixture cannot touch a host.
const assert = require('node:assert/strict');
const { randomBytes, randomUUID } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

async function verifyLostRestart({ page, db, request, serverId, instanceId, commands }) {
  const base = '/servers/' + serverId + '/runtime-services/actions';
  const path = '**/api/v1' + base;
  const restarts = () => commands.filter((entry) => entry.command.endsWith('/restart'));
  const restart = page.locator('.runtime-list').getByRole('button', { name: '重启', exact: true });
  const dialog = page.getByRole('dialog', { name: '重启服务' });
  const requests = [];
  let first;
  await page.route(path, async (route) => {
    if (route.request().method() !== 'POST') return route.continue();
    const input = route.request().postDataJSON();
    requests.push(input.requestId);
    if (first) return route.continue();
    const response = await route.fetch();
    assert.equal(response.status(), 201);
    first = (await response.json()).data;
    assert.equal(first.id, input.requestId);
    assert.equal(first.status, 'UNCERTAIN');
    await route.abort('connectionreset');
  });
  await restart.click();
  await dialog.getByText(/Host B.*Docker.*orders/).waitFor();
  await dialog.getByRole('button', { name: '重启', exact: true }).click();
  await dialog.getByRole('alert').filter({ hasText: '未收到执行回执' }).waitFor();
  await dialog.getByRole('button', { name: '重试原请求' }).waitFor();
  assert.equal(restarts().length, 1);

  // Push the confirmed operation out of the server's newest 20. These unrelated rows
  // only exercise history pagination and must never dispatch another SSH request.
  await db
    .insertInto('runtime_operations')
    .values(
      Array.from({ length: 21 }, (_, i) => ({
        ...first,
        id: randomUUID(),
        name: 'other-' + i,
        instance_id: 'other-' + i,
        created_at: first.created_at + i + 1,
        status: 'SUCCEEDED',
      })),
    )
    .execute();
  const recent = await request('GET', base);
  assert.equal(recent.length, 20);
  assert(!recent.some((row) => row.id === first.id));
  const exact = page.waitForResponse(
    (r) => new URL(r.url()).pathname === '/api/v1' + base + '/' + first.id && r.ok(),
  );
  await page.reload();
  await exact;
  const history = page.locator('.runtime-history');
  const recovered = history.locator('li').filter({ hasText: 'orders' });
  await recovered.filter({ hasText: '结果待核对' }).waitFor();
  await recovered.getByText('上次确认', { exact: true }).waitFor();
  assert(await history.evaluate((element) => element.open));
  const check = page.waitForResponse(
    (r) => new URL(r.url()).pathname === '/api/v1' + base + '/' + first.id + '/check' && r.ok(),
  );
  await recovered.getByRole('button', { name: '核对实例状态' }).click();
  assert.equal((await (await check).json()).data.observed, 'RUNNING');
  assert.equal(restarts().length, 1);
  // The original POST is replayed with the same ID when its lookup is unavailable.
  const lookup = path + '/' + first.id;
  await page.route(
    lookup,
    (route) =>
      route.fulfill({
        status: 503,
        contentType: 'application/json',
        body: '{"error":{"message":"offline"}}',
      }),
    { times: 1 },
  );
  await page.reload();
  await history.getByText(/上次确认的请求尚未取得回执/).waitFor();
  await history.getByRole('button', { name: '重试原请求' }).click();
  await recovered.filter({ hasText: '结果待核对' }).waitFor();
  assert.deepEqual(requests, [first.id, first.id]);
  assert.equal(restarts().length, 1);
  await restart.click();
  await dialog.getByRole('button', { name: '重启', exact: true }).click();
  await page.getByRole('status').filter({ hasText: 'orders · 重启 · 命令成功' }).waitFor();
  assert.equal(requests.length, 3);
  assert.notEqual(requests[2], first.id);
  assert.equal(restarts().length, 2);
  assert(
    restarts().every((entry) => entry.host === serverId && entry.command.includes(instanceId)),
  );
  const audit = await db
    .selectFrom('audit_logs')
    .where('resource_id', '=', serverId)
    .where('action', '=', 'runtime_service.restart')
    .select('details_json')
    .execute();
  assert.deepEqual(
    audit.map((entry) => JSON.parse(entry.details_json).operationId).sort(),
    [first.id, requests[2]].sort(),
  );
  console.log(
    'PASS dropped restart reply, exact recovery beyond 20, read-only state check, original request replay and separately confirmed restart',
  );
}

async function verifyMixedService({ page, request, projectId, hostA, hostB, url }) {
  const path = '/projects/' + projectId + '/services';
  const address = { name: '混合入口', url: url + '?view=all&mode=compact' };
  const service = await request('POST', path, {
    name: '混合部署',
    slug: 'hybrid',
    addresses: [address],
  });
  await request('POST', path, { name: '无地址服务', slug: 'no-address' });
  const monitorPath = '/service-monitors/' + service.id;
  await page.goto('/#/service-management/' + service.id + '/edit');
  const add = page.getByRole('button', { name: '添加部署位置' });
  const rows = page.locator('.monitor-location-editor');
  await add.click();
  await rows.nth(0).getByLabel('服务器').selectOption(hostA);
  await rows
    .nth(0)
    .getByRole('button', { name: /orders.*Docker/ })
    .click();
  await add.click();
  await rows.nth(1).getByLabel('服务器').selectOption(hostB);
  await rows
    .nth(1)
    .getByRole('button', { name: /orders@blue.service.*已停止/ })
    .click();
  assert.equal(await page.getByLabel('服务名称').inputValue(), service.name);
  assert.equal((await request('GET', monitorPath)).revision, 0);
  await page.getByRole('button', { name: '保存', exact: true }).click();
  await page.waitForURL('**/#/service-management/' + service.id);
  await page.reload();
  const saved = await request('GET', monitorPath);
  assert.deepEqual(
    saved.locations.map(({ serverId, type, selector, logsEnabled }) => [
      serverId,
      type,
      selector,
      logsEnabled,
    ]),
    [
      [hostA, 'DOCKER', { kind: 'CONTAINER_NAME', name: 'orders' }, true],
      [hostB, 'SYSTEMD', { kind: 'SYSTEMD_UNIT', unit: 'orders@blue.service' }, true],
    ],
  );
  for (const location of saved.locations) {
    const row = page.locator('.monitor-deployment').filter({ hasText: location.serverName });
    const href = await row.getByRole('link', { name: '查看此位置日志' }).getAttribute('href');
    assert.equal(new URLSearchParams(href.split('?')[1]).get('locationId'), location.id);
  }
  await page.goto('/#/projects');
  const project = page.locator('.project-card').filter({ hasText: 'Orders' });
  const expand = project.getByRole('button', { name: '展开项目详情' });
  await expand.waitFor();
  assert.equal(await project.locator('.project-service-entry').count(), 2);
  await expand.click();
  assert.equal(await project.locator('.project-service-entry').count(), 3);
  await project.getByText('暂无访问地址').waitFor();
  const verifyAddress = async (container) => {
    await container.getByText(address.url, { exact: true }).waitFor();
    assert.equal(await container.getByRole('button', { name: '混合入口，探测设置' }).count(), 1);
    await container.getByRole('button', { name: '复制「混合入口」的地址' }).click();
    await container.getByText('已复制「混合入口」的地址').waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), address.url);
  };
  await verifyAddress(project);
  await page.goto('/#' + path);
  await verifyAddress(page.locator('.project-service-card').filter({ hasText: service.name }));
  await page.goto('/#' + path + '?serviceId=' + service.id);
  await verifyAddress(page.locator('.project-service-detail'));
  console.log(
    'PASS persisted Docker and stopped systemd bindings, location-specific log links and copy/settings across project, list and details',
  );
}

async function run() {
  const directory = await mkdtemp(join(tmpdir(), 'veyops-monitor-browser-'));
  const password = randomBytes(16).toString('hex');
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
  const { SshService } = require('../../apps/api/dist/infrastructure/ssh/ssh.service');
  const { TaskWorkerService } = require('../../apps/api/dist/modules/tasks/task-worker.service');
  const hostA = randomUUID(),
    hostB = randomUUID(),
    containerA = 'a'.repeat(64),
    containerB = 'b'.repeat(64),
    original = 'c'.repeat(64);
  const commands = [];
  const ssh = {
    async withDocker(target, opts, run) {
      const { Readable } = require('node:stream');
      const { EngineError } = require('../../apps/api/dist/infrastructure/docker/engine');
      const id = target.id === hostA ? containerA : containerB;
      return run({
        json: async (path) => {
          commands.push({ host: target.id, command: path });
          if (path === '/info') return { ID: target.id, ServerVersion: 'fixture' };
          if (path === '/containers/json?all=1')
            return [
              {
                Id: id,
                Names: ['/orders'],
                Image: 'fixture:v1',
                State: 'running',
                Status: 'Up 2 hours',
              },
            ];
          const imageId = 'sha256:' + 'd'.repeat(64);
          if (path === '/images/' + encodeURIComponent(imageId) + '/json')
            return { Id: imageId, Os: 'linux', Config: {} };
          if (path !== '/containers/' + id + '/json') throw new EngineError(404);
          return {
            Id: id,
            Name: '/orders',
            Image: imageId,
            HostConfig: {},
            State: { Status: 'running', Running: true },
            Mounts: [],
            NetworkSettings: { Networks: {}, Ports: {} },
            Config: { Image: 'fixture:v1', Tty: true, Env: ['PRIVATE=browser-fixture-secret'] },
          };
        },
        stream: async (path) => {
          commands.push({ host: target.id, command: path });
          if (path.startsWith('/containers/' + containerB + '/logs?'))
            return Readable.from([Buffer.from('orders on Host B is ready\n')]);
          assert.equal(path, '/containers/' + containerB + '/restart');
          if (commands.filter((x) => x.command.endsWith('/restart')).length === 1)
            throw Error('SSH disconnected after dispatch');
          return Readable.from([]);
        },
      });
    },
    async execute(target, command, options) {
      commands.push({ host: target.id, command });
      if (command.includes('systemctl list-unit-files')) {
        return { exitCode: 0, stdout: 'VEYOPS_UNIT_FILES\norders@blue.service disabled\n' };
      }
      if (command.includes('event-acceptance')) {
        options.onData?.('event-acceptance\n', 'stdout');
        return { exitCode: 0, stdout: 'event-acceptance\n' };
      }
      throw Error('Unexpected SSH command');
    },
  };
  let app, browser, page;
  try {
    const module = await Test.createTestingModule({ imports: [AppModule] })
      .overrideProvider(SshService)
      .useValue(ssh)
      .compile();
    app = module.createNestApplication({ logger: false });
    configureApp(app);
    app.useStaticAssets(process.env.WEB_DIST || resolve(__dirname, '../../apps/web/dist'));
    await app.listen(0, '127.0.0.1');
    const base = await app.getUrl();
    browser = await chromium.launch({
      channel: process.env.BROWSER_CHANNEL || 'chrome',
      executablePath: process.env.BROWSER_EXECUTABLE_PATH,
      headless: true,
    });
    const ctx = await browser.newContext({ baseURL: base });
    await ctx.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: base });
    await ctx.route('**/browser-fixture/**', (route) =>
      route.fulfill({ contentType: 'text/plain', body: 'address-opened' }),
    );
    const request = async (method, path, data) => {
      const r = await ctx.request.fetch('/api/v1' + path, { method, data });
      const body = await r.json();
      assert(r.ok(), method + ' ' + path + ' ' + JSON.stringify(body));
      return body.data;
    };
    await request('POST', '/auth/login', { username: 'root', password });
    const updated = randomBytes(16).toString('hex');
    await request('POST', '/auth/change-password', {
      currentPassword: password,
      newPassword: updated,
    });
    await request('POST', '/auth/login', { username: 'root', password: updated });
    const db = app.get(DatabaseService).db;
    const cred = await request('POST', '/credentials', {
      name: 'fixture',
      type: 'SSH_PASSWORD',
      secret: { password: randomUUID() },
    });
    for (const [id, name] of [
      [hostA, 'Host A'],
      [hostB, 'Host B'],
    ])
      await db
        .insertInto('servers')
        .values({
          id,
          name,
          host: 'fixture.invalid',
          username: 'ops',
          host_key_fingerprint: 'SHA256:' + randomBytes(32).toString('base64').replace(/=+$/, ''),
          credential_id: cred.id,
          created_at: 1,
          updated_at: 1,
        })
        .execute();
    const project = await request('POST', '/projects', { name: 'Orders', slug: 'orders' });
    const addresses = ['订单入口', '接口', '管理后台'].map((name, i) => ({
      name,
      url: base + '/browser-fixture/' + i + '/' + 'orders-'.repeat(32),
    }));
    const service = await request('POST', '/projects/' + project.id + '/services', {
      name: '订单服务',
      slug: 'web',
      addresses,
    });
    const monitor = await request('PATCH', '/service-monitors/' + service.id, {
      expectedRevision: 0,
      locations: [hostA, hostB].map((serverId) => ({
        serverId,
        type: 'DOCKER',
        selector: { kind: 'CONTAINER_NAME', name: 'orders' },
        logsEnabled: false,
        monitorEnabled: true,
        alertsEnabled: true,
      })),
    });
    const locB = monitor.locations.find((l) => l.serverId === hostB).id;
    const now = Date.now(),
      eventId = randomUUID();
    for (const l of monitor.locations) {
      const seeded = await db
        .updateTable('service_monitor_observations')
        .set({
          status: l.id === locB ? 'FAILED' : 'RUNNING',
          message: 'fixture',
          instances_json: '[]',
          config_key: 'fixture',
          next_at: now + 60000,
          lease: null,
          lease_until: 0,
          checked_at: now,
        })
        .where('location_id', '=', l.id)
        .executeTakeFirst();
      assert.equal(seeded.numUpdatedRows, 1n);
    }
    const event = (location_id, id, created_at, failed) => ({
      id,
      location_id,
      kind: failed ? 'FAILED' : 'RUNNING',
      status: failed ? 'FAILED' : 'RUNNING',
      level: failed ? 'FAILURE' : 'NORMAL',
      message: failed ? 'orders exited' : 'A ready',
      created_at,
      instances_json: JSON.stringify([{ id: failed ? original : containerA, name: 'orders' }]),
    });
    await db
      .insertInto('service_monitor_events')
      .values([
        event(locB, eventId, now, true),
        ...Array.from({ length: 21 }, (_, i) =>
          event(
            monitor.locations.find((l) => l.serverId === hostA).id,
            randomUUID(),
            now + 1 + i,
            false,
          ),
        ),
      ])
      .execute();
    const plan = await request('POST', '/operation-plans', {
      name: '告警主机排查',
      steps: [{ name: '诊断', command: 'echo event-acceptance' }],
    });
    const fixedPlan = await request('POST', '/operation-plans', {
      name: '固定在 A 的方案',
      entryStartId: 'begin',
      canvas: {
        model: 'FLOW_V2',
        nodes: [
          {
            id: 'begin',
            type: 'START',
            name: '开始',
            position: { x: 0, y: 0 },
            start: { execution: { serverId: hostA } },
          },
          {
            id: 'check',
            type: 'FUNCTION',
            operation: 'SHELL',
            name: '诊断',
            position: { x: 260, y: 0 },
            shell: { command: 'echo event-acceptance' },
          },
          {
            id: 'end',
            type: 'END',
            name: '完成',
            position: { x: 520, y: 0 },
            finish: { workspaceRetention: 'ALWAYS_CLEAN', artifacts: [] },
          },
        ],
        edges: [
          { from: 'begin', to: 'check' },
          { from: 'check', to: 'end' },
        ],
        endpoints: [{ startId: 'begin', endId: 'end' }],
        templates: [],
      },
    });
    const conflicting = await request('POST', '/commands/preview', { serverIds: [hostA] });
    const refusal = await ctx.request.post('/api/v1/operation-plans/' + plan.id + '/preview', {
      data: {
        serverIds: [hostA],
        version: 1,
        confirmed: true,
        expectedTargetHash: conflicting.targetHash,
        monitorEventId: eventId,
      },
    });
    assert.equal(refusal.status(), 409);
    page = await ctx.newPage();
    page.on('pageerror', (e) => console.error('Browser error:', e.message));
    page.setDefaultTimeout(35000);
    await page.goto('/#/projects');
    await page.setViewportSize({ width: 390, height: 844 });
    const card = page.locator('.project-service-entry').filter({ hasText: '订单服务' });
    const open = card.getByRole('link', { name: '打开「订单入口」（新标签页）' });
    const copy = card.getByRole('button', { name: '复制「订单入口」的地址' });
    await open.waitFor();
    assert.equal(await card.locator('.project-access-link').count(), 3);
    assert.equal(await card.getByRole('button', { name: '显示地址' }).count(), 0);
    await open.focus();
    await page.keyboard.press('Tab');
    assert(await copy.evaluate((el) => document.activeElement === el));
    await page.keyboard.press('Enter');
    await card.getByText('已复制「订单入口」的地址').waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), addresses[0].url);
    assert.deepEqual(
      await card.locator('code.project-access-url').allTextContents(),
      addresses.map((a) => a.url),
    );
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await page.reload();
    await open.waitFor();
    assert.equal(await card.locator('code.project-access-url').count(), 3);
    const popup = ctx.waitForEvent('page');
    await open.focus();
    await page.keyboard.press('Enter');
    const linked = await popup;
    await linked.waitForLoadState();
    assert.equal(linked.url(), addresses[0].url);
    assert.equal(await linked.locator('body').innerText(), 'address-opened');
    await linked.close();
    console.log(
      'PASS 390px project card, three long URLs, keyboard copy, always-visible text and new-tab navigation',
    );
    await page.setViewportSize({ width: 1280, height: 850 });
    await page.getByRole('checkbox', { name: '仅看异常' }).click();
    await page.waitForURL(/#\/projects\?abnormal=true/);
    await page.getByRole('checkbox', { name: '仅看异常', checked: true }).waitFor();
    await page.getByRole('link', { name: /Host B.*故障/ }).click();
    await page.locator('.monitor-events').getByRole('link', { name: 'Host B' }).click();
    await page.getByText('原实例已消失', { exact: false }).waitFor();
    const replacement = page.getByRole('link', { name: 'orders', exact: true });
    assert((await replacement.getAttribute('href')).includes(containerB));
    await replacement.click();
    await page.locator('.runtime-list > li').filter({ hasText: 'orders' }).waitFor();
    await page.getByRole('button', { name: '导出与对比容器配置' }).click();
    const configDialog = page.getByRole('dialog', { name: '导出与对比容器配置' });
    const configText = configDialog.getByRole('textbox', { name: '配置文本' });
    await configText.waitFor();
    assert.match(await configText.inputValue(), /services:/);
    assert.doesNotMatch(await configText.inputValue(), /browser-fixture-secret/);
    await configDialog.getByLabel('查看方式').selectOption('run');
    assert.match(await configText.inputValue(), /^'docker' 'run'/);
    assert.doesNotMatch(await configText.inputValue(), /browser-fixture-secret/);
    await page.keyboard.press('Escape');
    await configDialog.waitFor({ state: 'hidden' });
    console.log(
      'PASS container reverse opens in the monitoring page and masks secrets in Compose and run exports',
    );

    await page.locator('.runtime-list summary').filter({ hasText: '更多操作' }).click();
    await page.getByRole('button', { name: '重建容器', exact: true }).click();
    const recreation = page.getByRole('dialog', { name: '重建容器 · orders' });
    await recreation.getByRole('button', { name: '预览重建' }).click();
    await recreation.getByRole('button', { name: '确认重建' }).waitFor();
    assert.doesNotMatch(await recreation.innerText(), /browser-fixture-secret/);
    await page.keyboard.press('Escape');
    await page.getByRole('button', { name: '容器重建记录' }).click();
    const receipts = page.getByRole('dialog', { name: '容器重建记录' });
    await receipts.getByText('暂无重建记录。').waitFor();
    await page.keyboard.press('Escape');
    console.log('PASS read-only recreation preview and history without confirming a cutover');
    await page.getByRole('link', { name: '返回告警位置' }).click();
    await page.getByRole('link', { name: '使用运维方案处置' }).click();
    await page.getByLabel('任务内容').selectOption(fixedPlan.id);
    await page.getByText(/此方案的固定服务器与告警位置冲突/).waitFor();
    assert(await page.getByRole('button', { name: '预览并执行' }).isDisabled());
    await page.getByLabel('任务内容').selectOption(plan.id);
    await page.getByRole('button', { name: '预览并执行' }).click();
    await page.getByRole('heading', { name: '确认执行目标' }).waitFor();
    await page.getByRole('button', { name: '确认执行', exact: true }).click();
    await page.waitForURL(/#\/tasks\/[\da-f-]+\?eventId=/);
    const taskId = page.url().match(/#\/tasks\/([\da-f-]+)/)[1];
    app.get(TaskWorkerService).start();
    let task;
    for (let i = 0; i < 100; i++) {
      task = await request('GET', '/tasks/' + taskId);
      if (!['PENDING', 'RUNNING', 'QUEUED', 'WAITING'].includes(task.status)) break;
      await new Promise((resolve) => setTimeout(resolve, 200));
    }
    assert.equal(task.status, 'SUCCESS');
    assert(commands.some((c) => c.command.includes('event-acceptance')));
    assert(commands.every((c) => c.host === hostB));
    await page.goto('/#/tasks/' + taskId);
    await page.getByRole('link', { name: '返回告警位置' }).click();
    const trace = page.getByRole('link', { name: /处置记录.*告警主机排查/ });
    await trace.waitFor();
    assert((await trace.getAttribute('href')).includes(taskId));
    const root = await db
      .selectFrom('users')
      .where('username', '=', 'root')
      .select('password_hash')
      .executeTakeFirstOrThrow();
    await db
      .insertInto('users')
      .values({
        id: randomUUID(),
        username: 'reader',
        role: 'VIEWER',
        password_hash: root.password_hash,
        created_at: now,
        updated_at: now,
      })
      .execute();
    const viewer = await browser.newContext({ baseURL: base });
    const login = await viewer.request.post('/api/v1/auth/login', {
      data: { username: 'reader', password: updated },
    });
    assert.equal(login.status(), 201);
    const read = await viewer.newPage();
    await read.goto(page.url());
    await read.getByText('原实例已消失', { exact: false }).waitFor();
    assert.equal(await read.getByRole('link', { name: '使用运维方案处置' }).count(), 0);
    await read.getByRole('link', { name: 'orders', exact: true }).click();
    await read.locator('.runtime-list > li').waitFor();
    assert.equal(await read.getByRole('button', { name: '重启', exact: true }).count(), 0);
    await read.getByRole('button', { name: '查看日志' }).click();
    await read.getByText('orders on Host B is ready').waitFor();
    await viewer.close();
    console.log(
      'PASS project fault → B event → replacement instance → published plan → completed task → original event and trace',
    );
    await page.getByRole('link', { name: 'orders', exact: true }).click();
    await verifyLostRestart({
      page,
      db,
      request,
      serverId: hostB,
      instanceId: containerB,
      commands,
    });
    await verifyMixedService({
      page,
      request,
      projectId: project.id,
      hostA,
      hostB,
      url: addresses[0].url,
    });
  } catch (e) {
    if (page)
      console.error(
        'Page at failure',
        page.url(),
        (
          await page
            .locator('body')
            .innerText()
            .catch(() => '')
        ).slice(0, 900),
      );
    throw e;
  } finally {
    await browser?.close();
    await app?.close();
    await rm(directory, { recursive: true, force: true });
  }
}
run().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
