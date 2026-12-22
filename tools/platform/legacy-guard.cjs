// Negative compatibility test. Only ever probe disposable databases, with
// the real Go host stopped and a random port. No work is enqueued.
const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const { fixture } = require('./fixture.cjs');

async function check(driver) {
  await fixture(driver, async ({ cli, env, sql, serve }) => {
    await serve({}, async ({ get }) => {
      assert.ok((await get('modules')).enabled.includes('nodes'));
    });
    const state = async () =>
      Promise.all([
        sql('select * from goose_db_version order by id'),
        sql('select * from kysely_migration order by name'),
        sql('select id, status from tasks order by id'),
        sql('select id, state from nodes order by id'),
        sql('select id from users order by id'),
      ]);
    const before = await state();
    assert.ok(before[0].length > 2);
    for (const [entry, failure] of [
      ['tools/node-management/legacy-refusal.cjs', null],
      ['apps/api/dist/main.js', /Startup failed/],
      ['apps/api/dist/worker.js', /Worker startup failed/],
    ]) {
      const result = spawnSync(process.execPath, [entry], {
        env: {
          ...env,
          TASK_EXECUTOR: 'ts',
          DATABASE_MIGRATION_OWNER: '',
          WORKER_ENABLED: 'false',
          PORT: '0',
          HOST: '127.0.0.1',
          VEYOPS_AI_AGENT_ENABLED: 'false',
        },
        encoding: 'utf8',
        timeout: 25000,
      });
      if (result.error) throw result.error;
      assert.equal(result.status, failure ? 1 : 0, result.stderr);
      const output = result.stdout + result.stderr;
      assert.doesNotMatch(output, /veyops (Worker|API) ready/);
      if (failure) assert.match(output, failure);
      assert.deepEqual(await state(), before);
    }
    cli('check-standalone');
    console.log(
      'PASS',
      driver,
      'registry guard, reference API and split Worker refused, ledgers unchanged',
    );
  });
}
(async () => {
  for (const driver of ['sqlite', 'postgres']) await check(driver);
})().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
