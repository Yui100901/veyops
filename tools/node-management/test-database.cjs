const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { randomUUID } = require('node:crypto');
const { once } = require('node:events');
const { Client } = require('pg');

// PostgreSQL backup restores an original schema name into an empty destination.
// Give each phase a separate generated database, never the supplied admin database.
async function withDatabases(driver, phases, work) {
  if (driver === 'sqlite') return work({});
  assert.equal(driver, 'postgres');
  assert.ok(
    process.env.VEYOPS_TEST_POSTGRES_URL,
    'Set VEYOPS_TEST_POSTGRES_URL to an isolated test cluster',
  );
  const url = new URL(process.env.VEYOPS_TEST_POSTGRES_URL);
  const admin = new Client({ connectionString: url.href });
  await admin.connect();
  const names = [];
  try {
    const db = {};
    for (const phase of phases) {
      const name = 'veyops_nodes_' + randomUUID().replaceAll('-', '');
      await admin.query('create database ' + name + ' template template0');
      names.push(name);
      const target = new URL(url);
      target.pathname = '/' + name;
      db[phase] = target.href;
    }
    await work(db);
  } finally {
    try {
      for (const name of names.reverse()) await admin.query('drop database ' + name);
    } finally {
      await admin.end();
    }
  }
}
// Kysely inspects relations across all schemas. Give each run a whole database
// so unrelated test suites can create and drop their own schemas concurrently.
if (require.main === module) {
  withDatabases('postgres', ['suite'], async ({ suite }) => {
    const [command, ...args] = process.argv.slice(2);
    assert.ok(command, 'Pass a test command');
    const child = spawn(command, args, {
      stdio: 'inherit',
      env: { ...process.env, VEYOPS_TEST_POSTGRES_URL: suite },
    });
    const [code] = await once(child, 'exit');
    process.exitCode = code ?? 1;
  }).catch((error) => {
    console.error(error);
    process.exitCode = 1;
  });
}
module.exports = { withDatabases };
