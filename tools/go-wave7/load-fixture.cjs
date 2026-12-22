// Only the test probe uses Kysely for measurements. The two services
// have distinct data directories, databases, sessions and workers.
const assert = require('node:assert/strict');
const { Kysely, PostgresDialect, SqliteDialect } = require('kysely');
const { Pool, types } = require('pg');
const { fixture } = require('../platform/fixture.cjs');

async function withLoadHost(driver, work) {
  await fixture(driver, async ({ env, root, serve }) => {
    assert.notEqual(root, process.env.DATA_DIR);
    if (driver === 'postgres') {
      assert.notEqual(
        new URL(env.DATABASE_URL).pathname,
        new URL(process.env.DATABASE_URL).pathname,
      );
    } else assert.notEqual(env.DATABASE_PATH, process.env.DATABASE_PATH);
    const dialect =
      driver === 'postgres'
        ? new PostgresDialect({
            pool: new Pool({
              connectionString: env.DATABASE_URL,
              types: {
                getTypeParser(oid, format) {
                  return oid === 20 && format !== 'binary'
                    ? Number
                    : types.getTypeParser(oid, format);
                },
              },
            }),
          })
        : new SqliteDialect({ database: require('better-sqlite3')(env.DATABASE_PATH) });
    const db = new Kysely({ dialect });
    try {
      await serve({}, async (ctx) => work({ ...ctx, db, data: root }));
    } finally {
      await db.destroy();
    }
  });
}
module.exports = { withLoadHost };
