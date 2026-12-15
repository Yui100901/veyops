const assert = require('node:assert/strict');
const { once } = require('node:events');
const { execFileSync } = require('node:child_process');
const { withHost } = require('./host.cjs');
const { createServer } = require('node:http');
const { randomBytes, randomUUID } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');

async function main() {
  assert.ok(process.env.VEYOPS_AGENT_GO_BINARY, 'Build the Go receipt helper first');
  const data = await mkdtemp(join(tmpdir(), 'veyops-turn-browser-'));
  const password = randomUUID();
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(data, 'app.db'),
    DATA_DIR: data,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
  });
  const release = Promise.withResolvers();
  let calls = 0;
  let graphProject;
  const provider = createServer(async (req, res) => {
    for await (const _chunk of req) {
      /* drain request */
    }
    const n = ++calls;
    if (n === 2) await release.promise;
    if (n === 3 || n === 6) {
      res.writeHead(503);
      res.end();
      return;
    }
    let message =
      n === 1 || n === 5
        ? {
            content: null,
            tool_calls: [
              {
                id: 'read-once',
                type: 'function',
                function: { name: 'list_projects', arguments: '{}' },
              },
            ],
          }
        : { content: n === 2 ? '会话恢复验收通过' : '原请求重试已完成' };
    if (n === 7) {
      message = {
        tool_calls: [
          {
            id: 'graph-proposal',
            type: 'function',
            function: {
              name: 'draft_execution_graph',
              arguments: JSON.stringify({
                projectId: graphProject,
                name: '站点草稿验收',
                buildCommand: 'mkdir -p dist',
                newService: { name: '新站点', serviceType: 'STATIC_SITE', slug: 'site' },
                newArtifacts: [
                  { name: '目录输出', kind: 'DIRECTORY', slug: 'web', relativePath: 'dist' },
                ],
              }),
            },
          },
        ],
      };
    } else if (n === 8) message = { content: '请审阅生成的站点草稿' };
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ choices: [{ message }] }));
  });
  let app, browser, gateway;
  try {
    provider.listen(0, '127.0.0.1');
    await once(provider, 'listening');
    if (process.argv.includes('--standalone')) {
      const binary = process.env.VEYOPS_AGENT_GO_BINARY;
      const env = {
        ...process.env,
        TASK_EXECUTOR: 'go',
        WORKER_ENABLED: 'true',
        VEYOPS_AI_AGENT_ENABLED: 'true',
      };
      execFileSync(binary, ['migrate'], { env, stdio: 'inherit' });
      await withHost(binary, ['serve', '--standalone'], env, verify);
      return;
    }
    const { Logger } = require('@nestjs/common');
    Logger.overrideLogger(false);
    const { createApp } = require('../../apps/api/dist/bootstrap');
    const { startGoGateway } = require('../../apps/api/dist/tests/helpers/go-gateway');
    app = await createApp();
    await app.listen(0, '127.0.0.1');
    gateway = await startGoGateway(
      process.env.VEYOPS_AGENT_GO_BINARY,
      await app.getUrl(),
      process.cwd(),
      'agent-policies',
    );
    await verify(gateway.origin);
  } finally {
    release.resolve();
    await browser?.close();
    await gateway?.close();
    await app?.close();
    provider.closeAllConnections();
    await new Promise((resolve) => provider.close(resolve));
    await rm(data, { recursive: true, force: true });
  }

  async function verify(origin) {
    browser = await chromium.launch({
      headless: true,
      executablePath: process.env.VEYOPS_CHROMIUM_EXECUTABLE,
    });
    const context = await browser.newContext({ baseURL: origin });
    async function api(method, path, data) {
      const r = await context.request.fetch('/api/v1' + path, { method, data });
      assert.ok(r.ok(), path + ' ' + r.status());
      return (await r.json()).data;
    }
    await api('POST', '/auth/login', { username: 'root', password });
    const nextPassword = randomUUID();
    await api('POST', '/auth/change-password', {
      currentPassword: password,
      newPassword: nextPassword,
    });
    await api('POST', '/auth/login', { username: 'root', password: nextPassword });
    await api('POST', '/ai/providers', {
      name: 'Browser fixture',
      baseUrl: 'http://127.0.0.1:' + provider.address().port + '/v1',
      model: 'fixture',
      apiKey: 'fixture-only',
      enabled: true,
      timeoutSeconds: 30,
    });
    const page = await context.newPage();
    const submitted = [];
    page.on('request', (r) => {
      if (r.method() === 'POST' && r.url().endsWith('/ai/chat')) submitted.push(r.postDataJSON());
    });
    const open = () => page.getByRole('button', { name: '展开 AI 助手' }).click();
    const send = async (text) => {
      await page.getByLabel('发送给 AI 助手的消息').fill(text);
      await page.getByRole('button', { name: '发送', exact: true }).click();
    };
    await page.goto('/');
    await open();
    await send('读取项目清单');
    await page.locator('.agent-message-tool').waitFor();
    await page.reload();
    await open();
    await page.getByRole('button', { name: '刷新回执' }).waitFor();
    await page.locator('.agent-message-tool').waitFor();
    const conversation = '/api/v1/ai/conversations/' + submitted[0].conversationId;
    // The model call still owns the turn after the browser reconnects.
    assert.equal((await context.request.delete(conversation)).status(), 409);
    release.resolve();
    await page.getByText('会话恢复验收通过', { exact: true }).waitFor();
    assert.equal(submitted.length, 1);
    assert.equal(calls, 2);
    await send('可重试的请求');
    const retry = page.getByRole('button', { name: '重试本轮消息' });
    await retry.waitFor();
    await page.reload();
    await open();
    await retry.click();
    await page.getByText('原请求重试已完成', { exact: true }).waitFor();
    assert.equal(submitted[1].runId, submitted[2].runId);
    assert.equal(calls, 4);
    await send('有工具回执后中断');
    await page.getByText('本轮已中断，已登记的工具结果可在此查看。', { exact: true }).waitFor();
    assert.equal(await retry.count(), 0);
    const path = '/ai/conversations/' + submitted[0].conversationId + '/messages';
    const messages = await api('GET', path);
    if (app) {
      const stored = await context.request.get((await app.getUrl()) + '/api/v1' + path);
      assert.equal(stored.status(), 200);
      assert.deepEqual(messages, (await stored.json()).data);
    }
    assert.deepEqual(
      messages.filter((m) => m.role === 'USER').map((m) => m.turnState),
      ['COMPLETED', 'COMPLETED', 'INTERRUPTED'],
    );
    assert.equal(messages.filter((m) => m.role === 'TOOL').length, 2);
    assert.equal(calls, 6);
    if (!app) {
      graphProject = (await api('POST', '/projects', { name: 'Agent site', slug: 'agent-site' }))
        .id;
      const path = '/projects/' + graphProject + '/execution-graph';
      const original = await api('GET', path);
      await send('生成站点草稿');
      await page.getByText('请审阅生成的站点草稿', { exact: true }).waitFor();
      await page.reload();
      await open();
      const apply = page.getByRole('button', { name: '采用并打开项目草稿' });
      await apply.waitFor();
      assert.equal((await api('GET', path)).revision, original.revision);
      const submittedDraft = page.waitForResponse((r) => r.url().endsWith('/ai-draft/apply'));
      await apply.click();
      const submission = await submittedDraft;
      assert.equal(submission.status(), 201, await submission.text());
      assert.ok(!submission.request().postData().includes('mkdir'));
      const { startId } = (await submission.json()).data;
      await page.waitForURL((url) => url.hash.includes(startId));
      const changed = await api('GET', path);
      assert.equal(changed.revision, original.revision + 1);
      assert.equal(changed.publishedVersion, original.publishedVersion);
      const flow = changed.draft.canvas.nodes.find((n) => n.id === startId);
      assert.equal(flow.name, '站点草稿验收');
      assert.ok(flow.start.release.serviceId);
      assert.equal(calls, 8);
      console.log('Applied one reviewed graph from its persisted receipt without publishing it.');
    }
    if (!app) await checkProviderOrder(context, api, provider.address().port);
    const deleted = await context.request.delete(conversation);
    assert.equal(deleted.status(), 204);
    assert.equal((await deleted.body()).length, 0);
    assert.equal((await context.request.get(conversation + '/messages')).status(), 404);
    console.log(
      'Browser recovered pending and completed receipts, safely retried the same request and preserved interrupted tool results.',
    );
  }
}
async function checkProviderOrder(context, api, port) {
  for (const name of ['Reserve A', 'Reserve B']) {
    await api('POST', '/ai/providers', {
      name,
      model: name.replace(' ', '-'),
      apiKey: randomUUID(),
      baseUrl: 'http://127.0.0.1:' + port + '/v1',
      enabled: true,
    });
  }
  const page = await context.newPage();
  await page.goto('/#/settings');
  const list = page.locator('.provider-list-ordered');
  const card = (name) =>
    list.locator('.provider-card').filter({ has: page.getByText(name, { exact: true }) });
  const check = async (...names) => {
    await list.locator('.provider-rank.primary').waitFor();
    assert.deepEqual(
      await list.locator('.provider-card:has(.provider-rank) strong').allTextContents(),
      names,
    );
    const saved = (await api('GET', '/ai/providers')).filter((p) => p.enabled);
    assert.deepEqual(
      saved.map((p) => p.name),
      names,
    );
    assert.deepEqual(
      saved.map((p) => p.priority),
      names.map((_, i) => i + 1),
    );
  };
  async function move(name, action, ...order) {
    const response = page.waitForResponse(
      (r) => r.request().method() === 'PUT' && r.url().endsWith('/ai/providers/order'),
    );
    await card(name).getByRole('button', { name: action, exact: true }).click();
    assert.equal((await response).status(), 200);
    await list.locator('.provider-card').first().getByText(order[0], { exact: true }).waitFor();
    await page.getByText('已更新连接顺序', { exact: false }).waitFor();
    await check(...order);
  }
  await check('Browser fixture', 'Reserve A', 'Reserve B');
  await move('Reserve B', '设为首选', 'Reserve B', 'Browser fixture', 'Reserve A');
  await move('Reserve A', '上移 Reserve A', 'Reserve B', 'Reserve A', 'Browser fixture');
  await move('Reserve B', '下移 Reserve B', 'Reserve A', 'Reserve B', 'Browser fixture');
  await move('Reserve A', '禁用', 'Reserve B', 'Browser fixture');
  await move('Reserve A', '启用', 'Reserve B', 'Browser fixture', 'Reserve A');
  await page.reload();
  await check('Reserve B', 'Browser fixture', 'Reserve A');
  await page.setViewportSize({ width: 390, height: 844 });
  assert.equal(await list.evaluate((el) => el.scrollWidth <= el.clientWidth + 1), true);
  await page.close();
  console.log('Model order survived reloading, promotion, reordering and disabling the primary.');
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
