const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { createHash, randomBytes, randomUUID } = require('node:crypto');
const { once } = require('node:events');
const fs = require('node:fs/promises');
const net = require('node:net');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

async function request(origin, path, cookie = '', body) {
  const r = await fetch(origin + '/api/v1' + path, {
    method: body ? 'POST' : 'GET',
    headers: { cookie, origin, 'content-type': 'application/json' },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(5000),
  });
  assert.ok(r.ok, path + ' returned ' + r.status);
  return r;
}
async function login(origin, password) {
  const r = await request(origin, '/auth/login', '', { username: 'root', password });
  const cookie = r.headers.getSetCookie()[0]?.split(';')[0];
  assert.ok(cookie?.startsWith('veyops_session='));
  return cookie;
}
async function withHost(binary, env, verify) {
  const socket = net.createServer().listen(0, '127.0.0.1');
  await once(socket, 'listening');
  const port = socket.address().port;
  await new Promise((resolve) => socket.close(resolve));
  const origin = 'http://127.0.0.1:' + port;
  const child = spawn(binary, ['serve'], {
    env: {
      ...env,
      HOST: '127.0.0.1',
      PORT: String(port),
      GO_CONTROL_MODULES: 'auth,credentials,task-logs',
      GO_READ_ROUTES: '',
      TS_UPSTREAM: 'http://127.0.0.1:1',
    },
    stdio: ['ignore', 'ignore', 'inherit'],
  });
  const exit = once(child, 'exit');
  try {
    const deadline = Date.now() + 10000;
    for (;;) {
      assert.ok(child.exitCode === null && !child.signalCode, 'Go host exited early');
      const ready = await fetch(origin + '/api/v1/auth/me', {
        signal: AbortSignal.timeout(500),
      }).catch(() => undefined);
      if (ready) {
        await ready.body?.cancel();
        if (ready.status === 401) break;
      }
      assert.ok(Date.now() < deadline, 'Go native authentication route did not become ready');
      await delay(50);
    }
    await verify(origin);
  } finally {
    let expired = false;
    const timeout = setTimeout(() => {
      expired = true;
      child.kill('SIGKILL');
    }, 8000);
    try {
      if (child.exitCode === null && !child.signalCode) child.kill('SIGTERM');
      const [code, signal] = await exit;
      assert.ok(!expired, 'Go host failed to stop');
      assert.ok(
        code === 0 || (process.platform === 'win32' && signal === 'SIGTERM'),
        'Unexpected Go host exit: ' + (signal ?? code),
      );
    } finally {
      clearTimeout(timeout);
    }
  }
}
const digest = async (path) =>
  createHash('sha256')
    .update(await fs.readFile(path))
    .digest('hex');
async function main() {
  assert.ok(
    process.env.VEYOPS_BINARY && process.env.VEYOPS_FROZEN_ROOT,
    'Set VEYOPS_BINARY and VEYOPS_FROZEN_ROOT',
  );
  const binary = resolve(process.env.VEYOPS_BINARY);
  const frozen = resolve(process.env.VEYOPS_FROZEN_ROOT);
  assert.ok(
    execFileSync('git', ['-C', frozen, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim() ===
      '4757176a9e33888eb86dceee6f0e86a2789b6f1f',
    'Expected the frozen migration baseline',
  );
  const root = await fs.mkdtemp(join(tmpdir(), 'veyops-restart-'));
  const password = randomUUID();
  const common = {
    ...process.env,
    NODE_ENV: 'production',
    WORKER_ENABLED: 'false',
    TASK_EXECUTOR: 'ts',
    DATABASE_CLIENT: 'sqlite',
    DATABASE_URL: '',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  };
  const at = (dir) => ({ ...common, DATA_DIR: dir, DATABASE_PATH: join(dir, 'app.db') });
  const source = join(root, 'source');
  const marker = randomBytes(32);
  try {
    await fs.mkdir(source);
    execFileSync(
      process.execPath,
      [join(frozen, 'tools/migration-baseline/capture.cjs'), 'seed', source],
      { cwd: frozen, env: at(source), stdio: 'inherit' },
    );
    Object.assign(process.env, at(source));
    const { createApp } = require(join(frozen, 'apps/api/dist/bootstrap'));
    require(require.resolve('@nestjs/common', { paths: [frozen] })).Logger.overrideLogger(false);
    const old = await createApp();
    let oldCookie;
    try {
      await old.listen(0, '127.0.0.1');
      oldCookie = await login(await old.getUrl(), password);
    } finally {
      await old.close();
    }
    await fs.mkdir(join(source, 'workspace'), { recursive: true });
    await fs.writeFile(join(source, 'workspace', 'release.marker'), marker);
    const { credential } = JSON.parse(await fs.readFile(join(source, 'fixture.json'), 'utf8'));
    const original = await digest(join(source, 'app.db'));
    for (const mode of ['fresh', 'upgrade']) {
      const target = join(root, mode);
      let cookie, credentialId;
      if (mode === 'upgrade') {
        await fs.cp(source, target, { recursive: true });
        cookie = oldCookie;
        credentialId = credential;
      } else {
        await fs.mkdir(target);
      }
      const env = at(target);
      execFileSync(binary, ['migrate'], { env, stdio: 'inherit' });
      for (let boot = 0; boot < 3; boot++)
        await withHost(binary, env, async (origin) => {
          if (mode === 'fresh' && boot === 0) {
            cookie = await login(origin, password);
            await request(origin, '/auth/dismiss-password-reminder', cookie, {});
            const r = await request(origin, '/credentials', cookie, {
              name: 'Restart fixture',
              type: 'SSH_PASSWORD',
              secret: { password: randomUUID() },
            });
            credentialId = (await r.json()).data.id;
          }
          const user = (await (await request(origin, '/auth/me', cookie)).json()).data;
          assert.equal(user.username, 'root');
          const uses = (
            await (await request(origin, '/credentials/' + credentialId + '/usage', cookie)).json()
          ).data;
          assert.equal(uses.total, mode === 'upgrade' ? 1 : 0);
          if (mode === 'upgrade') {
            const logs = (
              await (
                await request(origin, '/tasks/10000000-0000-4000-8000-000000000003/logs', cookie)
              ).json()
            ).data;
            assert.equal(logs.content, '历史任务完成\n');
            assert.equal(logs.nextOffset, Buffer.byteLength(logs.content));
            assert.deepEqual(
              await fs.readFile(join(target, 'workspace', 'release.marker')),
              marker,
            );
            assert.equal(
              await fs.readFile(join(target, 'artifacts', 'fixture.txt'), 'utf8'),
              'synthetic workspace artifact\n',
            );
          }
        });
      console.log('SQLite', mode, 'passed initial boot and two restarts with the original session');
    }
    assert.equal(await digest(join(source, 'app.db')), original, 'Backup database was modified');
  } finally {
    await fs.rm(root, { recursive: true, force: true });
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
