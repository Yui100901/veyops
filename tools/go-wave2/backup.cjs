const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { randomBytes } = require('node:crypto');
const fs = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const root = resolve(__dirname, '../..');
const frozen = process.env.VEYOPS_FROZEN_ROOT || root;
const binary = resolve(process.env.VEYOPS_BINARY || 'veyops');
const dbClient = process.argv[2];

async function check(url, schema) {
  const dir = await fs.mkdtemp(join(tmpdir(), 'veyops-backup-parity-'));
  const key = randomBytes(32).toString('hex');
  const configuration = (name) => ({
    ...process.env,
    NODE_ENV: 'production',
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
    ENCRYPTION_KEY: key,
    ADMIN_PASSWORD: 'migration-fixture-only',
    DATABASE_CLIENT: dbClient,
    DATA_DIR: join(dir, name),
    DATABASE_PATH: join(dir, name, 'app.db'),
    DATABASE_URL: url || '',
  });
  const source = configuration('original');
  const ts = (op, path, env) =>
    execFileSync(
      process.execPath,
      [join(frozen, 'apps/api/dist/core/database/backup-cli.js'), op, path],
      { cwd: frozen, env },
    );
  const go = (op, path, env) => execFileSync(binary, ['backup', op, path], { env, stdio: 'pipe' });
  const old = join(dir, 'typescript-backup'),
    current = join(dir, 'go-backup');
  async function resetSchema() {
    if (!url) return;
    assert.match(schema, /^veyops_test_[a-f0-9]{32}$/);
    const { Client } = require('pg');
    const db = new Client({ connectionString: url });
    await db.connect();
    try {
      await db.query('drop schema "' + schema + '" cascade; create schema "' + schema + '"');
    } finally {
      await db.end();
    }
  }
  try {
    await fs.mkdir(source.DATA_DIR);
    execFileSync(
      process.execPath,
      [join(frozen, 'tools/migration-baseline/capture.cjs'), 'seed', dir],
      { cwd: frozen, env: source },
    );
    const { project } = JSON.parse(await fs.readFile(join(dir, 'fixture.json'), 'utf8'));
    await require('./trigger-archive.cjs').seedTriggerArchive(source, project);
    const recovery = require('./backup-recovery.cjs');
    await fs.mkdir(join(source.DATA_DIR, 'logs'), { recursive: true });
    const payload = await fs.open(join(source.DATA_DIR, 'logs', 'recovery-fixture'), 'w');
    try {
      await payload.truncate(32 * 1024 * 1024);
    } finally {
      await payload.close();
    }
    await recovery.fullDisk(binary, source, dbClient);
    ts('create', old, source);
    go('verify', old, source);
    go('create', current, source);
    assert.throws(() => go('create', current, source));
    assert.throws(() => go('restore', old, source));
    assert.throws(() => go('verify', old, { ...source, ENCRYPTION_KEY: '00'.repeat(32) }));
    for (const [restore, artifact, label] of [
      [go, old, 'from-ts'],
      [ts, current, 'from-go'],
    ]) {
      await resetSchema();
      const env = configuration(label);
      if (label === 'from-ts' && process.platform !== 'win32') {
        await recovery.interruptedRestore(binary, artifact, configuration('interrupted'));
        await resetSchema();
      }
      restore('restore', artifact, env);
      if (label === 'from-ts') {
        execFileSync(process.execPath, [join(__dirname, 'restored-trigger-routes.cjs')], {
          env,
          stdio: 'inherit',
        });
      }
      // The saved schema is still the frozen one until the old reader
      // has exited. All subsequent application reads use standalone Go.
      await recovery.recoveredAccount(binary, env, project);
      assert.equal(
        await fs.readFile(join(env.DATA_DIR, 'artifacts/fixture.txt'), 'utf8'),
        'synthetic workspace artifact\n',
      );
      if (url) {
        const { Client } = require('pg');
        const db = new Client({ connectionString: url });
        await db.connect();
        try {
          assert.equal(
            (await db.query("select status from tasks where name='Baseline historical task'"))
              .rows[0].status,
            'SUCCESS',
          );
        } finally {
          await db.end();
        }
      } else {
        const db = require('better-sqlite3')(env.DATABASE_PATH, { readonly: true });
        try {
          assert.equal(
            db.prepare("select status from tasks where name='Baseline historical task'").get()
              .status,
            'SUCCESS',
          );
        } finally {
          db.close();
        }
      }
    }
    await fs.appendFile(join(old, 'artifacts/fixture.txt'), 'tampered');
    assert.throws(() => go('verify', old, source));
    console.log(
      dbClient,
      'TS ↔ Go backup/restore, occupied target, key and checksum checks passed',
    );
  } finally {
    await fs.rm(dir, { recursive: true, force: true });
  }
}
async function main() {
  if (dbClient === 'sqlite') await check();
  else if (dbClient === 'postgres' && process.env.VEYOPS_TEST_POSTGRES_URL) {
    const { withIsolatedPostgres } = require('../../apps/api/dist/tests/helpers/isolated-postgres');
    await withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL, check);
  } else throw new Error('choose sqlite or postgres with VEYOPS_TEST_POSTGRES_URL');
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
