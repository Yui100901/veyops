const assert = require('node:assert/strict');
const { execFileSync, spawnSync } = require('node:child_process');
const { randomBytes, randomUUID } = require('node:crypto');
const { join, resolve } = require('node:path');
const { mkdtemp, rm, mkdir, readdir, readFile } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { setTimeout: delay } = require('node:timers/promises');
const { Client } = require('pg');
const { withDatabases } = require('./test-database.cjs');
const { withSSHServer } = require('./fixtures.cjs');
const { withPeer } = require('./gateway-fixture.cjs');
const { withNodeSession } = require('./host.cjs');

const phases = ['source', 'upgrade', 'restore', 'rollback'];

// Never print the captured output, including on assertion failure.
async function verifyLogs(env, output, secrets) {
  let files = 0;
  for (const { DATA_DIR } of Object.values(env)) {
    const dir = join(DATA_DIR, 'logs');
    const entries = await readdir(dir, { recursive: true, withFileTypes: true }).catch((e) => {
      if (e.code === 'ENOENT') return [];
      throw e;
    });
    for (const entry of entries) {
      if (!entry.isFile()) continue;
      files++;
      output.push(await readFile(join(entry.parentPath, entry.name)));
    }
  }
  assert.ok(files > 0, 'Expected SSH task logs');
  const text = Buffer.concat(output).toString();
  assert.ok(!/vn[cr]_[0-9a-f]{64}/.test(text), 'Device token in host or task logs');
  for (const value of secrets)
    assert.ok(value && !text.includes(value), 'Credential found in host or task logs');
}

async function withRoom(driver, check) {
  const previous = process.env.VEYOPS_BEFORE_NODE_BINARY;
  const current = process.env.VEYOPS_NODE_BINARY;
  assert.ok(
    previous && current && previous !== current,
    'Supply separate before and after binaries',
  );
  const root = await mkdtemp(join(tmpdir(), 'veyops-upgrade-'));
  const secret = randomBytes(32).toString('hex');
  const password = randomUUID();
  try {
    await withDatabases(driver, phases, (urls) =>
      withPeer((peer, trust) =>
        withSSHServer('隔离 Web-01', (first) =>
          withSSHServer('隔离 Web-02', async (second) => {
            const env = {};
            const output = [];
            const capture = (chunk) => output.push(chunk);
            for (const phase of phases) {
              const data = join(root, phase);
              await mkdir(data);
              env[phase] = {
                ...process.env,
                ...trust,
                DATABASE_CLIENT: driver,
                DATABASE_PATH: join(data, 'app.db'),
                DATABASE_URL: urls[phase] ?? '',
                DATA_DIR: data,
                WEB_DIST: resolve('apps/web/dist'),
                ADMIN_PASSWORD: password,
                COOKIE_SECURE: 'false',
                WORKER_ENABLED: 'true',
                TASK_EXECUTOR: 'go',
                ENCRYPTION_KEY: secret,
              };
            }
            function cli(phase, binary, ...args) {
              const result = spawnSync(binary, args, {
                env: env[phase],
                encoding: 'utf8',
                timeout: 60000,
              });
              capture(Buffer.from((result.stdout ?? '') + (result.stderr ?? '')));
              const error = (result.stderr ?? '')
                .replaceAll(secret, '[hidden]')
                .replaceAll(password, '[hidden]')
                .replaceAll(env[phase].DATABASE_URL || 'unused://', '[hidden]');
              if (result.error) throw result.error;
              assert.equal(
                result.status,
                0,
                phase + ' ' + args[0] + ' failed: ' + error.slice(-600),
              );
            }
            function rejectLegacyHost(phase) {
              execFileSync(process.execPath, [join(__dirname, 'legacy-refusal.cjs')], {
                env: { ...env[phase], WORKER_ENABLED: 'false' },
                stdio: 'inherit',
              });
            }
            function backup(phase, binary, name) {
              const path = join(root, name);
              cli(phase, binary, 'backup', 'create', path);
              cli(phase, binary, 'backup', 'verify', path);
              return path;
            }
            function restore(phase, binary, path) {
              cli(phase, binary, 'backup', 'restore', path);
            }
            function start(phase, binary, run) {
              for (let i = 0; i < 2; i++) cli(phase, binary, 'migrate');
              cli(phase, binary, 'check-standalone');
              return withNodeSession(binary, env[phase], run, capture);
            }
            async function sql(phase, text, params = []) {
              if (driver === 'postgres') {
                const client = new Client({ connectionString: env[phase].DATABASE_URL });
                await client.connect();
                let index = 0;
                try {
                  return (
                    await client.query(
                      text.replaceAll('?', () => '$' + ++index),
                      params,
                    )
                  ).rows;
                } finally {
                  await client.end();
                }
              }
              const { DatabaseSync } = require('node:sqlite');
              const db = new DatabaseSync(env[phase].DATABASE_PATH, { timeout: 5000 });
              try {
                return db
                  .prepare(text)
                  .all(...params)
                  .map((row) => ({ ...row }));
              } finally {
                db.close();
              }
            }
            await check({
              driver,
              previous,
              current,
              peer,
              hosts: [first, second],
              backup,
              restore,
              start,
              cli,
              rejectLegacyHost,
              sql,
            });
            await verifyLogs(env, output, [
              secret,
              password,
              peer.token,
              first.credentialInput.secret.password,
              second.credentialInput.secret.password,
            ]);
            console.log('PASS', driver, 'no cleartext credentials in host, CLI or task logs');
          }),
        ),
      ),
    );
  } finally {
    await rm(root, { recursive: true, force: true });
  }
}

async function waitStatus(get, id, status, limit = 16000) {
  const end = Date.now() + limit;
  let last;
  while (Date.now() < end) {
    last = (await get('tasks/' + id)).status;
    if (last === status) return;
    await delay(100);
  }
  throw Error('Expected ' + status + ' but saw ' + last);
}
module.exports = { withRoom, waitStatus };
