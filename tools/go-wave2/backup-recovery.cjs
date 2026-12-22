const assert = require('node:assert/strict');
const { spawn, execFileSync } = require('node:child_process');
const { once } = require('node:events');
const fs = require('node:fs/promises');
const { withHost } = require('../go-wave7/host.cjs');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

async function recoveredAccount(binary, env, project) {
  const host = {
    ...env,
    TASK_EXECUTOR: 'go',
    WORKER_ENABLED: 'true',
    VEYOPS_AI_AGENT_ENABLED: 'false',
    // A generated replacement root would have a different password.
    ADMIN_PASSWORD: 'different-password-on-restore',
  };
  for (const command of ['migrate', 'check-standalone'])
    execFileSync(binary, [command], { env: host, stdio: 'inherit' });
  await withHost(binary, ['serve', '--standalone'], host, async (origin) => {
    const api = origin + '/api/v1/auth';
    assert.equal((await fetch(api + '/status')).status, 200);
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
  });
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
