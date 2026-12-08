// Run after npm run build. The browser, HTTP API, database and task worker are real.
// Archive I/O is replaced here. service-postgres-recovery.cjs exercises that path with PostgreSQL.
const assert = require('node:assert/strict');
const { randomBytes, randomUUID } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

async function run() {
  const dataDir = await mkdtemp(join(tmpdir(), 'veyops-protection-browser-'));
  const initial = randomBytes(20).toString('hex');
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(dataDir, 'test.db'),
    DATA_DIR: dataDir,
    ADMIN_PASSWORD: initial,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
  });
  require('reflect-metadata');
  const { Test } = require('@nestjs/testing');
  const { AppModule } = require('../../apps/api/dist/app.module');
  const { configureApp } = require('../../apps/api/dist/bootstrap');
  const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
  const { TaskWorkerService } = require('../../apps/api/dist/modules/tasks/task-worker.service');
  const {
    PostgresProtectionEngine,
    ProtectionEngineError,
  } = require('../../apps/api/dist/modules/service-protection/postgres-protection-engine');
  const sha256 = 'a'.repeat(64);
  const hosts = ['生产库', '备份机', '演练机'].map((name) => ({ id: randomUUID(), name }));
  const [production, vault, validation] = hosts;
  let checks = 0;
  const engine = {
    async backup(id, source, storage) {
      assert.equal(source.target.id, production.id);
      assert.equal(storage.target.id, vault.id);
      return {
        id,
        path: storage.directory + '/' + id + '.dump',
        size: 4096,
        sha256,
        sourceSystemId: '1',
        sourceHostId: '1'.repeat(32),
        storageHostId: '2'.repeat(32),
      };
    },
    async verify(copy, _storage, target, marker) {
      assert.equal(copy.sha256, sha256);
      assert.equal(target.target.id, validation.id);
      assert.equal(marker.value, 'ok');
      checks++;
      if (checks > 1) throw new ProtectionEngineError('INTEGRITY_FAILED');
      return { database: 'veyops_verify_fixture', systemId: '2' };
    },
  };
  let app, browser, currentPage;
  try {
    const test = await Test.createTestingModule({ imports: [AppModule] })
      .overrideProvider(PostgresProtectionEngine)
      .useValue(engine)
      .compile();
    app = test.createNestApplication({ logger: false });
    configureApp(app);
    app.useStaticAssets(resolve(__dirname, '../../apps/web/dist'));
    await app.listen(0, '127.0.0.1');
    browser = await chromium.launch({
      headless: true,
      channel: process.env.BROWSER_CHANNEL || 'chrome',
      executablePath: process.env.BROWSER_EXECUTABLE_PATH,
    });
    const origin = await app.getUrl();
    const admin = await browser.newContext({ baseURL: origin });
    async function request(ctx, method, route, data) {
      const resp = await ctx.request.fetch('/api/v1' + route, { method, data });
      const body = await resp.json();
      assert(resp.ok(), method + ' ' + route + ' ' + JSON.stringify(body));
      return body.data;
    }
    const login = (ctx, username, pass) =>
      request(ctx, 'POST', '/auth/login', { username, password: pass });
    await login(admin, 'root', initial);
    await request(admin, 'POST', '/auth/change-password', {
      currentPassword: initial,
      newPassword: password,
    });
    await login(admin, 'root', password);
    const db = app.get(DatabaseService).db;
    const root = await db
      .selectFrom('users')
      .select('password_hash')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    for (const [username, role] of [
      ['reader', 'VIEWER'],
      ['operator', 'OPERATOR'],
    ]) {
      await db
        .insertInto('users')
        .values({
          id: randomUUID(),
          username,
          role,
          password_hash: root.password_hash,
          created_at: 1,
          updated_at: 1,
        })
        .execute();
    }
    const credential = (name, type, secret) =>
      request(admin, 'POST', '/credentials', { name, type, secret });
    const ssh = await credential('SSH account', 'SSH_PASSWORD', { password: randomUUID() });
    const pg = await credential('Database account', 'USERNAME_PASSWORD', {
      username: 'fixture',
      password: randomUUID(),
    });
    const sshMeta = await db
      .selectFrom('credentials')
      .select('nonce')
      .where('id', '=', ssh.id)
      .executeTakeFirstOrThrow();
    for (const host of hosts) {
      await db
        .insertInto('servers')
        .values({
          ...host,
          host: host.id + '.invalid',
          username: 'ops',
          credential_id: ssh.id,
          automatic_execution_credential_nonce: sshMeta.nonce,
          host_key_fingerprint: 'SHA256:' + randomBytes(32).toString('base64').replace(/=+$/, ''),
          created_at: 1,
          updated_at: 1,
        })
        .execute();
    }
    const project = await request(admin, 'POST', '/projects', {
      name: '数据演练',
      slug: 'protection-test',
    });
    const svc = await request(admin, 'POST', '/projects/' + project.id + '/services', {
      name: '订单业务',
      slug: 'orders',
    });
    const base = '/projects/' + project.id + '/services/' + svc.id + '/data-protection';
    const detail = '/#/projects/' + project.id + '/services?serviceId=' + svc.id;
    const panel = detail + '&panel=data-protection';
    const browserErrors = [];
    async function pageFor(ctx, path) {
      const page = await ctx.newPage();
      currentPage = page;
      page.setDefaultTimeout(14000);
      page.on('pageerror', (e) => browserErrors.push(e.message));
      await page.goto(path);
      return page;
    }
    const edit = await pageFor(admin, detail);
    const protectedRequests = await edit.evaluate(
      () =>
        performance.getEntriesByType('resource').filter((r) => r.name.includes('/data-protection'))
          .length,
    );
    assert.equal(protectedRequests, 0);
    await edit.getByRole('link', { name: '数据保护', exact: true }).click();
    await edit.getByText('此服务尚未配置 PostgreSQL 数据保护。').waitFor();
    await edit.getByRole('button', { name: '配置数据保护' }).click();
    const form = edit.getByRole('dialog', { name: 'PostgreSQL 保护设置' });
    await form.getByLabel('源库服务器').selectOption(production.id);
    await form
      .getByLabel('存放服务器')
      .locator('option[value="' + production.id + '"][disabled]')
      .waitFor({ state: 'attached' });
    await form.getByLabel('数据库名').fill('orders');
    await form.getByLabel('源库数据库凭据').selectOption(pg.id);
    await form.getByLabel('存放服务器').selectOption(vault.id);
    await form.getByLabel('存放目录').fill('/srv/backups/postgres');
    await form.getByLabel('启用定时备份').check();
    await form.getByLabel('五段 Cron').fill('0 3 * * *');
    await form.getByLabel('计划时区').fill('Asia/Shanghai');
    await form.getByLabel('配置验证环境').check();
    await form.getByLabel('验证服务器').selectOption(validation.id);
    await form.getByLabel('验证数据库凭据').selectOption(pg.id);
    await form.getByLabel('核对业务表或标记').check();
    await form.getByRole('textbox', { name: '业务表' }).fill('health');
    await form.getByLabel('标记列').fill('marker');
    await form.getByLabel('预期标记值').fill('ok');
    await form.getByRole('button', { name: '保存设置' }).click();
    await edit.getByText(/0 3 \* \* \* · Asia\/Shanghai/).waitFor();
    await edit.getByText('演练机 · postgres').waitFor();
    const worker = app.get(TaskWorkerService);
    async function finishTask(ctx, id, expected = 'SUCCESS') {
      for (let n = 0; n < 100; n++) {
        await worker.tick();
        const task = await request(ctx, 'GET', '/tasks/' + id);
        if (task.status === expected) return;
        assert(
          ['PENDING', 'RUNNING'].includes(task.status),
          JSON.stringify({ id, status: task.status }),
        );
        await new Promise((r) => setTimeout(r, 50));
      }
      throw Error('Worker timed out ' + id);
    }
    const operator = await browser.newContext({ baseURL: origin });
    await login(operator, 'operator', password);
    const operate = await pageFor(operator, panel);
    await operate.getByRole('button', { name: '立即备份' }).waitFor();
    assert.equal(await operate.getByRole('button', { name: '保护设置' }).count(), 0);
    const submission = operate.waitForResponse(
      (r) =>
        new URL(r.url()).pathname === '/api/v1' + base + '/backups' &&
        r.request().method() === 'POST',
    );
    await operate.getByRole('button', { name: '立即备份' }).click();
    const { taskId } = (await (await submission).json()).data;
    await finishTask(operator, taskId);
    await operate.getByRole('button', { name: '刷新' }).click();
    await operate.getByRole('button', { name: '备份副本' }).click();
    const row = operate.locator('.protection-table tbody tr').first();
    await row.getByText('生产库 · orders').waitFor();
    await row.locator('summary').click();
    await row.getByText(sha256).waitFor();
    await operate.locator('.protection-metrics').getByText('尚未验证恢复').waitFor();
    const beforeDrill = await request(operator, 'GET', base);
    const id = beforeDrill.latestBackup.id;
    assert.equal(beforeDrill.config.check, null);
    assert.equal(beforeDrill.config.source.credentialId, undefined);
    await row.getByRole('button', { name: '固定', exact: true }).click();
    await row.getByText('已存放 · 已固定').waitFor();
    await row.getByRole('button', { name: '恢复演练' }).click();
    const confirm = operate.getByRole('dialog', { name: '恢复演练' });
    await confirm.getByText(/演练机.*临时空库/).waitFor();
    const verifyReq = operate.waitForResponse((r) => r.url().endsWith('/copies/' + id + '/verify'));
    await confirm.getByRole('button', { name: '开始演练' }).click();
    const verifyId = (await (await verifyReq).json()).data.taskId;
    await finishTask(operator, verifyId);
    await operate.getByRole('button', { name: '刷新' }).click();
    await operate.getByText('演练机 · veyops_verify_fixture').waitFor();
    assert.equal(checks, 1);
    await operate.getByRole('button', { name: '备份副本' }).click();
    await row.getByRole('button', { name: '恢复演练' }).click();
    const secondVerify = operate.waitForResponse((r) =>
      r.url().endsWith('/copies/' + id + '/verify'),
    );
    await confirm.getByRole('button', { name: '开始演练' }).click();
    await finishTask(operator, (await (await secondVerify).json()).data.taskId, 'FAILED');
    await operate.getByRole('button', { name: '刷新' }).click();
    await operate.getByRole('status').filter({ hasText: '副本完整性校验失败' }).waitFor();
    await operate.getByRole('button', { name: '清理过期副本' }).click();
    const cleanup = operate.getByRole('dialog', { name: '清理过期副本' });
    await cleanup.getByText(/已固定/).waitFor();
    await cleanup.getByRole('button', { name: '取消' }).click();
    assert.equal(
      (await request(operator, 'GET', base)).jobs.filter((j) => j.kind === 'CLEANUP').length,
      0,
    );
    const viewer = await browser.newContext({
      baseURL: origin,
      viewport: { width: 390, height: 844 },
    });
    await login(viewer, 'reader', password);
    const read = await pageFor(viewer, panel);
    await read.getByText('已存放 · 已固定').waitFor();
    const stats = read.locator('.protection-metrics');
    assert(
      (await stats.getByRole('link', { name: '查看任务' }).last().getAttribute('href')).endsWith(
        verifyId,
      ),
    );
    assert.equal(
      await read
        .getByRole('button', {
          name: /^(配置数据保护|保护设置|立即备份|恢复演练|固定|取消固定|清理过期副本)$/,
        })
        .count(),
      0,
    );
    assert(await read.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    const denied = await viewer.request.post('/api/v1' + base + '/backups', { data: {} });
    assert.equal(denied.status(), 403);
    await read.getByRole('link', { name: '返回订单业务' }).click();
    await read.getByRole('link', { name: '数据保护', exact: true }).waitFor();
    assert.deepEqual(browserErrors, []);
    console.log(
      'PASS Chromium: service detail, optional configuration, scheduled backup, check marker, operator backup/pin/isolated drill, integrity failure with prior successful evidence retained, cleanup cancellation, role restrictions, task evidence and 390px viewport.',
    );
  } catch (error) {
    if (currentPage)
      console.error(
        'Browser at failure:',
        currentPage.url(),
        (
          await currentPage
            .locator('body')
            .innerText()
            .catch(() => '')
        ).slice(0, 2000),
      );
    throw error;
  } finally {
    await browser?.close();
    await app?.close();
    await rm(dataDir, { recursive: true, force: true });
  }
}
run().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
