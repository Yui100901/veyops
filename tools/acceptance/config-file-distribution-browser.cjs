// Build the API and Web, then run on Linux with Python 3, Playwright Core and Chromium.
// The loopback SSH server accepts only the production configuration-file helper. Each
// fixture account maps the single approved path to its own temporary directory.
const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createHash, generateKeyPairSync, randomBytes, randomUUID } = require('node:crypto');
const { once } = require('node:events');
const { chmod, mkdir, mkdtemp, readFile, rm, stat, writeFile } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');
const { Server, utils } = require('ssh2');

async function run() {
  const data = await mkdtemp(join(tmpdir(), 'veyops-config-browser-'));
  const password = randomUUID() + randomUUID(),
    initialPassword = randomUUID() + randomUUID();
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(data, 'db'),
    DATA_DIR: data,
    ADMIN_PASSWORD: initialPassword,
    COOKIE_SECURE: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    WORKER_ENABLED: 'false',
  });
  require('reflect-metadata');
  const { Test } = require('@nestjs/testing');
  const { AppModule } = require('../../apps/api/dist/app.module');
  const { configureApp } = require('../../apps/api/dist/bootstrap');
  const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
  const { configFileAgent } = require('../../apps/api/dist/modules/servers/config-file-agent');
  const { shellQuote } = require('../../apps/api/dist/modules/pipelines/pipeline.validation');
  const { TaskWorkerService } = require('../../apps/api/dist/modules/tasks/task-worker.service');
  const hosts = ['web-a', 'web-b', 'web-c'],
    file = 'web-settings.json',
    requestedPath = '/opt/fixture/' + file;
  const name = (host) => join(data, host, file);
  const current = '{"channel":"canary"}\n',
    previous = '{"channel":"stable"}\n',
    outside = '{"channel":"operator-change"}\n';
  const expectedCommand = 'exec python3 -I -S -c ' + shellQuote(configFileAgent);
  const key = generateKeyPairSync('rsa', { modulusLength: 2048 }).privateKey.export({
    type: 'pkcs1',
    format: 'pem',
  });
  const fingerprint = createHash('sha256').update(utils.parseKey(key).getPublicSSH()).digest('hex');
  const clients = new Set();
  let loseNextReplyFor;
  const secret = randomUUID(),
    writes = [];
  const ssh = new Server({ hostKeys: [key] }, (client) => {
    let host;
    clients.add(client);
    client.on('error', () => {}).on('close', () => clients.delete(client));
    client.on('authentication', (ctx) => {
      if (ctx.method !== 'password' || ctx.password !== secret || !hosts.includes(ctx.username))
        return ctx.reject(['password']);
      host = ctx.username;
      ctx.accept();
    });
    client.on('ready', () =>
      client.on('session', (accept) =>
        accept().on('exec', (acceptExec, reject, { command }) => {
          if (command !== expectedCommand) return reject();
          const stream = acceptExec();
          let input = '';
          stream.on('data', (chunk) => {
            input += chunk;
            if (input.length > 8192) stream.destroy();
          });
          stream.on('end', () => {
            const request = JSON.parse(input);
            if (
              request.path !== requestedPath ||
              !['read', 'apply', 'restore'].includes(request.action)
            ) {
              stream.exit(1);
              stream.end();
              return;
            }
            if (request.action !== 'read') writes.push([host, request.action]);
            const process = spawn('python3', ['-I', '-S', '-c', configFileAgent], {
              stdio: ['pipe', 'pipe', 'pipe'],
            });
            const loseReply = request.action === 'apply' && host === loseNextReplyFor;
            if (loseReply) loseNextReplyFor = undefined;
            process.stdout.on('data', (bytes) => {
              if (!loseReply) stream.write(bytes);
            });
            process.stderr.resume();
            process.on('close', (code) => {
              stream.exit(code ?? 1);
              stream.end();
            });
            process.stdin.end(JSON.stringify({ ...request, path: name(host) }));
          });
        }),
      ),
    );
  });
  let app, browser, gateway;
  try {
    for (const host of hosts) await mkdir(join(data, host));
    await writeFile(name(hosts[0]), current);
    await writeFile(name(hosts[1]), previous);
    await chmod(name(hosts[1]), 0o640);
    ssh.listen(0, '127.0.0.1');
    await once(ssh, 'listening');
    const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
    app = module.createNestApplication({ logger: false });
    configureApp(app);
    app.useStaticAssets(resolve(__dirname, '../../apps/web/dist'));
    await app.listen(0, '127.0.0.1');
    const binary = process.env.VEYOPS_CONFIG_WORKER_BINARY;
    let origin = await app.getUrl();
    if (binary) {
      const { workerGateway } = require('../go-wave3/gateway.cjs');
      gateway = await workerGateway(binary, origin);
      origin = gateway.origin;
    } else app.get(TaskWorkerService).start();
    browser = await chromium.launch({
      ...(process.env.BROWSER_EXECUTABLE_PATH
        ? { executablePath: process.env.BROWSER_EXECUTABLE_PATH }
        : { channel: process.env.BROWSER_CHANNEL || 'chrome' }),
    });
    const ctx = await browser.newContext({ baseURL: origin });
    async function request(method, path, body, session = ctx) {
      const res = await session.request.fetch('/api/v1' + path, { method, data: body });
      assert.ok(
        res.ok(),
        method + ' ' + path + ' returned ' + res.status() + ' ' + (await res.text()),
      );
      return (await res.json()).data;
    }
    await request('POST', '/auth/login', { username: 'root', password: initialPassword });
    await request('POST', '/auth/change-password', {
      currentPassword: initialPassword,
      newPassword: password,
    });
    await request('POST', '/auth/login', { username: 'root', password });
    const credential = await request('POST', '/credentials', {
      name: '配置验收',
      type: 'SSH_PASSWORD',
      secret: { password: secret },
    });
    const ids = hosts.map(() => randomUUID());
    const db = app.get(DatabaseService).db;
    await db
      .insertInto('servers')
      .values(
        hosts.map((host, index) => ({
          id: ids[index],
          name: host,
          host: '127.0.0.1',
          username: host,
          port: ssh.address().port,
          credential_id: credential.id,
          host_key_fingerprint: fingerprint,
          created_at: Date.now(),
          updated_at: Date.now(),
        })),
      )
      .execute();
    const group = await request('POST', '/server-groups', { name: '配置测试组', serverIds: ids });
    const page = await ctx.newPage();
    page.setDefaultTimeout(18000);
    await page.goto('/#/servers');
    await page.getByRole('button', { name: '配置对比' }).click();
    await page.getByRole('link', { name: '配置文件', exact: true }).click();
    await page.getByLabel('服务器分组', { exact: true }).selectOption(group.id);
    await page.getByLabel('参考机', { exact: true }).selectOption(ids[0]);
    await page.getByLabel('目标文件路径').fill(requestedPath);
    await page.getByLabel('替换前校验').selectOption('JSON');
    await page.getByLabel('敏感文件，仅显示摘要').uncheck();
    const firstRequest = page.waitForResponse(
      (r) => r.url().endsWith('/config-files/previews') && r.request().method() === 'POST',
    );
    await page.getByRole('button', { name: '预览文件差异' }).click();
    const initialResult = await firstRequest;
    assert.ok(
      initialResult.ok(),
      'Initial group preview: ' + initialResult.status() + ' ' + (await initialResult.text()),
    );
    const initialStates = (await initialResult.json()).data.targets.map((t) => t.state).sort();
    assert.deepEqual(initialStates, ['DIFFERENT', 'MISSING', 'SAME']);
    const report = page.getByRole('region', { name: '文件差异预览' });
    await report.getByText('文件不存在').waitFor();
    assert.equal(await report.getByLabel('web-a', { exact: true }).isDisabled(), true);
    await report.getByText('查看差异').first().click();
    await report
      .getByLabel('web-b 的文件差异')
      .getByText(/"channel":"stable"/)
      .waitFor();
    await report.getByLabel('web-b', { exact: true }).check();
    await report.getByLabel('web-c', { exact: true }).check();
    await report.getByRole('button', { name: /核对分发名单/ }).click();
    const dialog = page.getByRole('dialog', { name: '确认配置文件分发' });
    assert.equal(await dialog.getByRole('button', { name: '确认分发' }).isDisabled(), true);
    await dialog.getByLabel('允许在 web-c 创建此文件').check();
    // An operation outside the platform after preview must not be overwritten.
    await writeFile(name('web-b'), outside);
    await dialog.getByRole('button', { name: '确认分发' }).click();
    await page.waitForURL(/#\/tasks\//);
    const originalUrl = page.url();
    await page.getByText('版本或路径冲突', { exact: true }).waitFor();
    await page.getByRole('button', { name: '恢复 web-c 的上一版' }).waitFor();
    assert.equal(await readFile(name('web-b'), 'utf8'), outside);
    assert.equal(await readFile(name('web-c'), 'utf8'), current);
    assert(!writes.some(([host]) => host === 'web-a'));
    await page.getByLabel('web-b', { exact: true }).check();
    await page.getByRole('button', { name: /重新预览所选失败机/ }).click();
    await report.getByLabel('web-b', { exact: true }).check();
    assert.equal(await report.getByRole('checkbox').count(), 1);
    await report.getByRole('button', { name: /核对分发名单/ }).click();
    loseNextReplyFor = 'web-b';
    await dialog.getByRole('button', { name: '确认分发' }).click();
    await page.getByText('执行结果未知', { exact: true }).waitFor();
    await page.getByRole('button', { name: '恢复 web-b 的上一版' }).click();
    await page.getByText(/仅在确认本次写入后恢复/).waitFor();
    assert.equal(await readFile(name('web-b'), 'utf8'), current);
    assert.equal((await stat(name('web-b'))).mode & 0o777, 0o640);
    await page.getByRole('button', { name: '确认单机恢复' }).click();
    await page.getByRole('heading', { name: '配置文件恢复结果' }).waitFor();
    await page.getByText('已恢复', { exact: true }).waitFor();
    assert.equal(await readFile(name('web-b'), 'utf8'), outside);
    await page.goto(originalUrl);
    await page.getByRole('link', { name: '发起文件对比' }).click();
    await page.getByLabel('对比范围').selectOption('servers');
    await page.getByRole('button', { name: /选择文件对比服务器/ }).click();
    await page.getByRole('menuitemcheckbox', { name: /web-b/ }).click();
    await page.keyboard.press('Escape');
    await page.getByLabel('目标文件路径').fill(requestedPath);
    await page.getByLabel('参考来源').selectOption('file');
    const marker = 'PRIVATE-' + randomUUID();
    await page.getByLabel('本地参考文件').setInputFiles({
      name: file,
      mimeType: 'application/json',
      buffer: Buffer.from(JSON.stringify({ marker })),
    });
    const result = page.waitForResponse(
      (r) => r.url().endsWith('/config-files/previews') && r.request().method() === 'POST',
    );
    await page.getByRole('button', { name: '预览文件差异' }).click();
    await report.getByText('敏感文件 · 仅显示摘要').waitFor();
    assert(!(await (await result).text()).includes(marker));
    assert.equal(await report.getByText('查看差异').count(), 0);
    assert.equal(await report.getByRole('checkbox').count(), 1);
    await request('POST', '/users', {
      username: 'file-reader',
      role: 'VIEWER',
      password: initialPassword,
    });
    const viewer = await browser.newContext({ baseURL: origin });
    await request(
      'POST',
      '/auth/login',
      { username: 'file-reader', password: initialPassword },
      viewer,
    );
    await request(
      'POST',
      '/auth/change-password',
      { currentPassword: initialPassword, newPassword: password },
      viewer,
    );
    await request('POST', '/auth/login', { username: 'file-reader', password }, viewer);
    const reader = await viewer.newPage();
    await reader.goto(originalUrl);
    await reader.getByText('版本或路径冲突', { exact: true }).waitFor();
    assert.equal(
      await reader.getByRole('button', { name: /重新预览所选失败机|恢复 .* 的上一版/ }).count(),
      0,
    );
    await reader.goto('/#/servers?comparison=files');
    await reader.getByRole('heading', { name: '服务器配置对比' }).waitFor();
    assert.equal(await reader.getByRole('form', { name: '配置文件对比条件' }).count(), 0);
    await viewer.close();
    console.log(
      'PASS Chromium + Nest + SQLite + pinned SSH: group and individual selection, real line diff, explicit creation, conflict isolation, fresh retry preview, per-host recovery with mode preserved, sensitive upload with digest-only report.',
    );
  } catch (error) {
    if (gateway && app) {
      const db = app.get(DatabaseService).db;
      console.error('Configuration-file receipts', {
        tasks: await db
          .selectFrom('tasks')
          .select(['status', 'attempt_count', 'error_summary'])
          .where('task_type', '=', 'CONFIG_FILE')
          .execute(),
        targets: await db.selectFrom('task_targets').select(['status', 'error_summary']).execute(),
        changes: await db.selectFrom('config_file_changes').select(['result']).execute(),
        writes,
      });
    }
    throw error;
  } finally {
    await browser?.close();
    await gateway?.stop();
    await app?.close();
    for (const client of clients) client.end();
    await new Promise((resolve) => ssh.close(resolve));
    await rm(data, { recursive: true, force: true });
  }
}
run().catch((err) => {
  console.error(err);
  process.exitCode = 1;
});
