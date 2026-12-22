// Exercise the documented npm entry points on a disposable DB. Each invocation
// gets its own process group so cleanup also stops Vite and the embedded host.
const assert = require('node:assert/strict');
const { spawn, spawnSync, execFileSync } = require('node:child_process');
const { randomUUID, randomBytes } = require('node:crypto');
const { once } = require('node:events');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { createServer } = require('node:net');
const { withDatabases } = require('../node-management/test-database.cjs');
const { eventually } = require('./fixture.cjs');

async function ports() {
  const sockets = [];
  try {
    for (let i = 0; i < 2; i++) {
      const s = createServer().listen(0, '127.0.0.1');
      sockets.push(s);
      await once(s, 'listening');
    }
    return sockets.map((s) => String(s.address().port));
  } finally {
    await Promise.all(sockets.map((s) => new Promise((resolve) => s.close(resolve))));
  }
}
async function launch(env, dev) {
  const api = 'http://127.0.0.1:' + env.PORT;
  const web = dev ? 'http://127.0.0.1:' + env.WEB_DEV_PORT : api;
  const child = spawn('npm', dev ? ['run', 'dev'] : ['start'], {
    env,
    detached: true,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let log = '';
  for (const stream of [child.stdout, child.stderr])
    stream.on('data', (b) => (log = (log + b).slice(-1500)));
  const closed = once(child, 'close');
  const request = (url) => fetch(url, { signal: AbortSignal.timeout(1200) }).catch(() => undefined);
  try {
    await eventually(async () => {
      if (child.exitCode !== null) throw new Error('Source host exited before readiness: ' + log);
      const r = await request(api + '/readyz/worker');
      if (!r?.ok || !(await r.json()).ready) return false;
      const asset = await request(web + '/');
      if (!asset?.ok) return false;
      const html = await asset.text();
      if (dev) return html.includes('/@vite/client');
      return html.includes('/assets/');
    }, 90000);
    const login = await fetch(web + '/api/v1/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', origin: web },
      body: JSON.stringify({ username: 'root', password: env.ADMIN_PASSWORD }),
    });
    assert.equal(login.status, 201, 'sign in through the active web origin');
    const cookie = login.headers.get('set-cookie').split(';')[0];
    const result = await fetch(web + '/api/v1/modules', { headers: { cookie } });
    assert.equal(result.status, 200);
    const { data } = await result.json();
    assert.ok(data.enabled.includes('nodes'));
    assert.equal(data.revision, 0);
    const processes = execFileSync('ps', ['-eo', 'pgid=,args='], { encoding: 'utf8' })
      .trim()
      .split('\n')
      .filter((s) => s.trim().split(/\s+/)[0] === String(child.pid));
    assert.equal(
      processes.filter((line) => line.includes('/artifacts/veyops serve --standalone')).length,
      1,
    );
    assert.ok(
      processes.every(
        (line) =>
          !line.includes('api/dist/') &&
          !line.includes('dist/main.js') &&
          !line.includes('dist/worker.js'),
      ),
    );
    console.log(
      'PASS',
      env.DATABASE_CLIENT,
      dev ? 'npm run dev and Vite proxy' : 'npm start and built React',
      'one standalone host and embedded Worker, Agent enabled:',
      env.VEYOPS_AI_AGENT_ENABLED,
    );
  } finally {
    if (child.exitCode === null && child.signalCode === null) process.kill(-child.pid, 'SIGTERM');
    const timer = setTimeout(() => {
      try {
        process.kill(-child.pid, 'SIGKILL');
      } catch {
        /* group already exited */
      }
    }, 12000);
    try {
      await closed;
    } finally {
      clearTimeout(timer);
    }
    await eventually(
      async () => !(await request(api + '/readyz/worker')) && !(await request(web + '/')),
    );
  }
}
async function check(driver) {
  await withDatabases(driver, ['start'], async (urls) => {
    const dir = await mkdtemp(join(tmpdir(), 'veyops-native-'));
    const [PORT, WEB_DEV_PORT] = await ports();
    const env = {
      ...process.env,
      PORT,
      WEB_DEV_PORT,
      HOST: '127.0.0.1',
      DATA_DIR: dir,
      DATABASE_CLIENT: driver,
      DATABASE_PATH: join(dir, 'native.db'),
      DATABASE_URL: urls.start || '',
      ADMIN_PASSWORD: randomUUID(),
      ENCRYPTION_KEY: randomBytes(32).toString('hex'),
      COOKIE_SECURE: 'false',
      VEYOPS_AI_AGENT_ENABLED: 'false',
      VEYOPS_PRESET: 'full',
      VEYOPS_MODULES: '',
      VEYOPS_MODULE_FILE: '',
      WORKER_ENABLED: 'true',
      TASK_EXECUTOR: 'go',
      TS_UPSTREAM: '',
      COMPOSE_PROFILES: '',
    };
    delete env.WEB_DIST;
    try {
      const old = spawnSync('npm', ['run', 'db:migrate'], {
        env: { ...env, TASK_EXECUTOR: 'ts' },
        encoding: 'utf8',
      });
      assert.notEqual(old.status, 0);
      assert.match(old.stderr, /old API and Worker/);
      const keyless = spawnSync(process.execPath, ['tools/runtime.cjs', 'dev'], {
        env: { ...env, ENCRYPTION_KEY: '' },
        timeout: 10000,
        encoding: 'utf8',
      });
      assert.equal(keyless.status, 1);
      assert.match(keyless.stderr, /ENCRYPTION_KEY/);
      if (driver === 'sqlite') assert.ok(!require('node:fs').existsSync(env.DATABASE_PATH));
      await launch(env, true);
      for (let i = 0; i < 2; i++) {
        execFileSync('npm', ['run', 'db:migrate'], { env, stdio: 'inherit' });
        await launch({ ...env, VEYOPS_AI_AGENT_ENABLED: i === 0 ? 'false' : 'true' }, false);
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
}
(async () => {
  for (const driver of process.argv.length > 2 ? process.argv.slice(2) : ['sqlite', 'postgres'])
    await check(driver);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
