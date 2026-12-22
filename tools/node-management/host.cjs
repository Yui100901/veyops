const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { randomBytes, randomUUID } = require('node:crypto');
const { join, resolve } = require('node:path');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');
const { withHost } = require('../go-wave7/host.cjs');

async function withNodeApp(verify, custom = {}) {
  const binary = process.env.VEYOPS_NODE_BINARY;
  assert.ok(binary, 'Set VEYOPS_NODE_BINARY to the compiled Go binary');
  const data = await mkdtemp(join(tmpdir(), 'veyops-nodes-'));
  const password = randomUUID();
  const env = {
    ...process.env,
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(data, 'app.db'),
    DATA_DIR: data,
    WEB_DIST: resolve('apps/web/dist'),
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'true',
    TASK_EXECUTOR: 'go',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ...custom,
  };
  try {
    execFileSync(binary, ['migrate'], { env });
    await withNodeSession(binary, env, verify);
  } finally {
    await rm(data, { recursive: true, force: true });
  }
}

async function withNodeSession(binary, env, verify, capture) {
  const password = env.ADMIN_PASSWORD;
  const data = env.DATA_DIR;
  const out = process.env.VEYOPS_NODE_SCREENSHOTS;
  await withHost(
    binary,
    ['serve', '--standalone'],
    env,
    async (origin) => {
      const browser = await chromium.launch({
        executablePath: process.env.VEYOPS_CHROMIUM_EXECUTABLE || '/usr/bin/chromium',
        headless: true,
      });
      const errors = [];
      try {
        const context = await browser.newContext({
          baseURL: origin,
          viewport: { width: 1460, height: 960 },
        });
        const page = await context.newPage();
        page.setDefaultTimeout(7000);
        page.on('pageerror', (e) => errors.push(e.message));
        async function call(method, path, data, status) {
          const response = await context.request.fetch('/api/v1/' + path, { method, data });
          assert.equal(
            response.status(),
            status ?? (method === 'POST' ? 201 : 200),
            method + ' ' + path + ' returned ' + response.status(),
          );
          const json = await response.json();
          return json.data ?? json.error;
        }
        const get = (path) => call('GET', path);
        const post = (path, data) => call('POST', path, data);
        const snap = async (name) => {
          if (out)
            await page.screenshot({
              path: join(out, name + '.png'),
              fullPage: true,
              animations: 'disabled',
              mask: [page.locator('.node-one-time, input[type=password]')],
            });
        };
        const fit = async () => {
          assert.equal(
            await page.evaluate(
              () => document.documentElement.scrollWidth <= window.innerWidth + 1,
            ),
            true,
            'page should fit the viewport',
          );
        };
        try {
          await post('auth/login', { username: 'root', password });
          await call('POST', 'auth/dismiss-password-reminder', {}, 200);
          await verify({ origin, page, context, browser, call, get, post, snap, fit, data });
          assert.deepEqual(errors, []);
        } catch (e) {
          console.error('At', page.url(), errors);
          await snap('failure').catch(() => {});
          throw e;
        }
      } finally {
        await browser.close();
      }
    },
    capture,
  );
}
module.exports = { withNodeApp, withNodeSession };
