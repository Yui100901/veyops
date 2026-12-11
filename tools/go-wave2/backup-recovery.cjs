const assert = require('node:assert/strict');
const { spawn, execFileSync } = require('node:child_process');
const { once } = require('node:events');
const fs = require('node:fs/promises');
const net = require('node:net');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

async function recoveredAccount(binary, env, project) {
  const listener = net.createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const port = listener.address().port;
  await new Promise((resolve) => listener.close(resolve));
  const child = spawn(binary, ['serve'], {
    env: {
      ...env,
      GO_CONTROL_MODULES: 'auth,execution-graphs',
      GO_READ_ROUTES: '',
      TASK_EXECUTOR: 'ts',
      HOST: '127.0.0.1',
      PORT: String(port),
      TS_UPSTREAM: 'http://127.0.0.1:1',
      // A generated replacement root would have a different password.
      ADMIN_PASSWORD: 'different-password-on-restore',
    },
    stdio: 'ignore',
  });
  const exited = once(child, 'exit');
  const api = 'http://127.0.0.1:' + port + '/api/v1/auth';
  try {
    let ready = false;
    for (let i = 0; i < 200 && child.exitCode === null; i++) {
      if ((await fetch(api + '/status').catch(() => null))?.ok) {
        ready = true;
        break;
      }
      await delay(25);
    }
    assert.ok(ready, 'restored Go authentication started');
    const login = await fetch(api + '/login', {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ username: 'root', password: env.ADMIN_PASSWORD }),
    });
    assert.equal(login.status, 201);
    const session = login.headers.getSetCookie()[0].split(';')[0];
    const me = await fetch(api + '/me', { headers: { cookie: session } });
    assert.equal((await me.json()).data.username, 'root');
    await require('./trigger-archive.cjs').checkTriggerArchive(api, session, project);
  } finally {
    child.kill();
    await exited;
  }
}

// Observe the real staging directory, then kill the CLI while the SQLite engine
// or PostgreSQL restore still targets a fresh destination. The signed source
// must remain usable even when defer-based cleanup cannot run.
async function interruptedRestore(binary, source, target) {
  const child = spawn(binary, ['backup', 'restore', source], { env: target, stdio: 'ignore' });
  const exited = once(child, 'exit');
  try {
    let killed = false;
    for (let i = 0; i < 10000 && child.exitCode === null; i++) {
      if (
        await fs.stat(join(target.DATA_DIR, '.veyops-restore')).then(
          () => true,
          () => false,
        )
      ) {
        killed = child.kill('SIGKILL');
        break;
      }
      await delay(1);
    }
    assert.ok(killed, 'observed an active restore');
    const [, signal] = await exited;
    assert.equal(signal, 'SIGKILL');
    execFileSync(binary, ['backup', 'verify', source], { env: target, stdio: 'pipe' });
  } finally {
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
  }
}
async function fullDisk(binary, sourceEnv, driver) {
  if (!process.env.VEYOPS_SMALL_BACKUP_FS) return;
  const root = await fs.mkdtemp(join(process.env.VEYOPS_SMALL_BACKUP_FS, driver + '-'));
  try {
    assert.throws(
      () =>
        execFileSync(binary, ['backup', 'create', join(root, 'output')], {
          env: sourceEnv,
          stdio: 'pipe',
        }),
      (err) => /no space left|disk is full|database or disk is full/i.test(String(err.stderr)),
    );
    assert.deepEqual(await fs.readdir(root), []);
  } finally {
    await fs.rm(root, { recursive: true, force: true });
  }
}
module.exports = { recoveredAccount, interruptedRestore, fullDisk };
