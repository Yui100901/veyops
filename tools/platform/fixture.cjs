const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const { randomBytes, randomUUID } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { join, resolve } = require('node:path');
const { tmpdir } = require('node:os');
const { setTimeout: delay } = require('node:timers/promises');
const { Client } = require('pg');
const { withDatabases } = require('../node-management/test-database.cjs');
const { withHost } = require('../go-wave7/host.cjs');

async function eventually(check, timeout = 10000) {
  const end = Date.now() + timeout;
  do {
    const value = await check();
    if (value) return value;
    await delay(100);
  } while (Date.now() < end);
  assert.fail('Timed out awaiting ' + check.toString().slice(0, 120));
}

async function fixture(driver, work, baseline) {
  const bin = process.env.VEYOPS_BINARY || process.env.VEYOPS_NODE_BINARY;
  assert.ok(bin, 'Set VEYOPS_BINARY to the current Go binary');
  const root = await mkdtemp(join(tmpdir(), 'veyops-platform-'));
  try {
    await withDatabases(driver, ['app'], async (urls) => {
      const env = {
        ...process.env,
        DATABASE_CLIENT: driver,
        DATABASE_PATH: join(root, 'app.db'),
        DATABASE_URL: urls.app || '',
        DATA_DIR: root,
        WEB_DIST: resolve('apps/web/dist'),
        ADMIN_PASSWORD: randomUUID(),
        COOKIE_SECURE: 'false',
        ENCRYPTION_KEY: randomBytes(32).toString('hex'),
        WORKER_ENABLED: 'true',
        TASK_EXECUTOR: 'go',
        VEYOPS_MODULES: '',
        VEYOPS_NODE_BINARY: bin,
      };
      const cli = (command, custom = {}, want, binary = bin) => {
        const res = spawnSync(binary, Array.isArray(command) ? command : [command], {
          env: { ...env, ...custom },
          encoding: 'utf8',
          timeout: 15000,
        });
        if (want) {
          assert.notEqual(res.status, 0);
          assert.match(res.stderr, want);
        } else assert.equal(res.status, 0, res.stderr);
        return res.stdout;
      };
      cli('migrate', {}, undefined, baseline || bin);
      async function sql(text, ...args) {
        if (driver === 'sqlite') {
          const { DatabaseSync } = require('node:sqlite');
          const db = new DatabaseSync(env.DATABASE_PATH);
          try {
            db.exec('pragma busy_timeout=5000');
            return db.prepare(text).all(...args);
          } finally {
            db.close();
          }
        }
        const client = new Client({ connectionString: env.DATABASE_URL });
        await client.connect();
        let i = 0;
        try {
          return (
            await client.query(
              text.replace(/\?/g, () => '$' + ++i),
              args,
            )
          ).rows;
        } finally {
          await client.end();
        }
      }
      async function serve(custom, verify, binary = bin, capture, faults) {
        const current = { ...env, ...custom };
        await withHost(
          binary,
          ['serve', '--standalone'],
          current,
          async (origin, child) => {
            async function login(username = 'root', password = current.ADMIN_PASSWORD) {
              let cookie = '';
              async function call(method, path, data, status = method === 'POST' ? 201 : 200) {
                const reply = await fetch(origin + '/api/v1/' + path, {
                  method,
                  body: data == null ? undefined : JSON.stringify(data),
                  headers: { cookie, 'content-type': 'application/json' },
                  signal: AbortSignal.timeout(15000),
                });
                const body = await reply.json();
                assert.equal(
                  reply.status,
                  status,
                  method + ' ' + path + ' ' + (body.error?.message || ''),
                );
                if (reply.headers.has('set-cookie'))
                  cookie = reply.headers.get('set-cookie').split(';')[0];
                return status >= 400 ? body.error : body.data;
              }
              await call('POST', 'auth/login', { username, password });
              return {
                call,
                get: (path) => call('GET', path),
                post: (path, body) => call('POST', path, body),
                cookie,
              };
            }
            const admin = await login();
            await admin.call('POST', 'auth/dismiss-password-reminder', {}, 200);
            await eventually(async () => {
              const r = await fetch(origin + '/readyz/worker');
              return r.ok && (await r.json()).ready;
            });
            await verify({ origin, login, child, ...admin });
          },
          capture,
          faults,
        );
      }
      await work({ bin, env, root, cli, sql, serve });
    });
  } finally {
    await rm(root, { recursive: true, force: true });
  }
}
module.exports = { fixture, eventually };
