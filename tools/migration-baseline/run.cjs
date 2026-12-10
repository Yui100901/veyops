const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { randomBytes } = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { withIsolatedPostgres } = require('../../apps/api/dist/tests/helpers/isolated-postgres');
const { Pool } = require('pg');

const root = path.resolve(__dirname, '../..');
const frozen = '4757176a9e33888eb86dceee6f0e86a2789b6f1f';
const client = process.argv[2];
const destination = process.argv[3];
if (!['sqlite', 'postgres'].includes(client) || !destination)
  throw Error('Usage: node tools/migration-baseline/run.cjs sqlite|postgres NEW_OUTPUT_DIRECTORY');
const git = (...args) => execFileSync('git', args, { cwd: root, encoding: 'utf8' }).trim();
assert.equal(git('rev-parse', 'pre-go-20261209^{commit}'), frozen);
// The harness can be developed on the migration branch. Always measure the frozen application.
git(
  'diff',
  '--exit-code',
  frozen,
  '--',
  'apps/api/src',
  'apps/web/src',
  'apps/web/public',
  'apps/web/index.html',
  'package-lock.json',
  'apps/api/package.json',
  'apps/api/tsconfig.json',
  'apps/web/package.json',
  'apps/web/vite.config.ts',
);
const out = path.resolve(destination);
fs.mkdirSync(out, { mode: 0o700 }); // refuse to overwrite a prior recording
const key = randomBytes(32).toString('hex');
const password = randomBytes(24).toString('hex');
fs.writeFileSync(path.join(out, 'fixture-key'), key, { mode: 0o600 });
fs.writeFileSync(path.join(out, 'fixture-password'), password, { mode: 0o600 });

async function capture(url, schema) {
  const admin = url ? new Pool({ connectionString: url, max: 1 }) : null;
  const backupDir = path.join(out, 'backup');
  function run(script, dataDir, extra = []) {
    const appUrl = url && new URL(url);
    if (appUrl) appUrl.searchParams.set('application_name', 'wave0_' + schema);
    execFileSync(process.execPath, [script, ...extra], {
      cwd: root,
      stdio: 'inherit',
      env: {
        ...process.env,
        NODE_ENV: 'production',
        WORKER_ENABLED: 'false',
        COOKIE_SECURE: 'false',
        ENCRYPTION_KEY: key,
        ADMIN_PASSWORD: password,
        DATA_DIR: dataDir,
        DATABASE_CLIENT: client,
        DATABASE_PATH: path.join(dataDir, 'database/app.db'),
        DATABASE_URL: appUrl?.toString() || '',
      },
    });
  }
  try {
    const source = path.join(out, 'source');
    run(path.join(__dirname, 'capture.cjs'), source, ['seed', out]);
    run('apps/api/dist/core/database/backup-cli.js', source, ['create', backupDir]);
    for (const pass of ['first', 'second']) {
      // Only the random schema created by withIsolatedPostgres is ever reset.
      if (admin) {
        assert.match(schema, /^veyops_test_[a-f0-9]{32}$/);
        assert.equal((await admin.query('select current_schema() as name')).rows[0].name, schema);
        await admin.query('DROP SCHEMA "' + schema + '" CASCADE');
        await admin.query('CREATE SCHEMA "' + schema + '"');
      }
      const target = path.join(out, pass);
      run('apps/api/dist/core/database/backup-cli.js', target, ['restore', backupDir]);
      run(path.join(__dirname, 'capture.cjs'), target, [pass, out]);
    }
    const actual = fs.readFileSync(path.join(out, 'first.json'), 'utf8');
    assert.equal(
      fs.readFileSync(path.join(out, 'second.json'), 'utf8'),
      actual,
      'two restores differ',
    );
    if (process.env.VEYOPS_BASELINE_RECORD !== '1')
      assert.equal(
        actual,
        fs.readFileSync(path.join(__dirname, 'expected.json'), 'utf8'),
        'TS contract drift',
      );
    const inventory = fs.readFileSync(path.join(out, 'inventory.tsv'), 'utf8');
    if (process.env.VEYOPS_BASELINE_RECORD !== '1')
      assert.equal(
        inventory,
        fs.readFileSync(path.join(__dirname, 'inventory.tsv'), 'utf8'),
        'route/handler inventory drift',
      );
    console.log(client + ': two independent restores match; baseline artifacts in ' + out);
  } finally {
    if (admin) await admin.end();
  }
}
async function main() {
  if (client === 'sqlite') return capture();
  const url = process.env.VEYOPS_TEST_POSTGRES_URL;
  if (!url) throw Error('PostgreSQL capture requires VEYOPS_TEST_POSTGRES_URL');
  await withIsolatedPostgres(url, capture);
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
