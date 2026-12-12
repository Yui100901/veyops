const assert = require('node:assert/strict');
const { sql } = require('kysely');

// Hold a durable boundary in the isolated fixture database. The server being
// terminated is the normal serve binary; it has no test-only execution hooks.
async function holdUpdate(db, driver, table, transition) {
  const trigger = 'fixture_hold_' + table;
  const execute = (text) => sql.raw(text).execute(db);
  if (driver === 'sqlite') {
    await execute(`create trigger ${trigger} before update of status on ${table}
      when ${transition} begin select raise(abort, 'fixture receipt held'); end`);
    return () => execute('drop trigger ' + trigger);
  }
  await execute(`create function ${trigger}() returns trigger language plpgsql as $$
    begin raise exception 'fixture receipt held'; end $$`);
  await execute(`create trigger ${trigger} before update of status on ${table}
    for each row when (${transition}) execute function ${trigger}()`);
  return async () => {
    await execute(`drop trigger ${trigger} on ${table}`);
    await execute(`drop function ${trigger}()`);
  };
}

async function crashBoundaries({ db, driver, gateway, json, host, dispatched, eventually }) {
  const command = 'fixture-output';
  const calls = () => dispatched.filter(([who, cmd]) => who === 'pass' && cmd === command).length;
  for (const beforeExecution of [true, false]) {
    const initial = calls();
    const releaseTask = await holdUpdate(
      db,
      driver,
      'tasks',
      "old.status='RUNNING' and new.status<>'RUNNING'",
    );
    const releaseTarget = beforeExecution
      ? await holdUpdate(db, driver, 'task_targets', "new.status='RUNNING'")
      : undefined;
    let id;
    const task = () =>
      db
        .selectFrom('tasks')
        .select(['status', 'attempt_count'])
        .where('id', '=', id)
        .executeTakeFirstOrThrow();
    const targets = () =>
      db.selectFrom('task_targets').select('status').where('task_id', '=', id).execute();
    const steps = () =>
      db.selectFrom('task_steps').select('status').where('task_id', '=', id).execute();
    try {
      ({ id } = await json('/commands/execute', { command, serverIds: [host], confirmed: true }));
      await eventually(
        async () =>
          (await task()).status === 'RUNNING' &&
          (await targets())[0]?.status === (beforeExecution ? 'PENDING' : 'SUCCESS'),
      );
      assert.equal(calls() - initial, beforeExecution ? 0 : 1);
      await gateway.stop('SIGKILL');
    } finally {
      if (releaseTarget) await releaseTarget();
      await releaseTask();
    }

    await db.updateTable('tasks').set({ lease_expires_at: 0 }).where('id', '=', id).execute();
    await db
      .updateTable('system_settings')
      .set({ updated_at: 0 })
      .where('key', '=', 'worker:sqlite-owner')
      .execute();
    await gateway.start();
    const expected = beforeExecution ? 'NEEDS_ATTENTION' : 'SUCCESS';
    await eventually(async () => (await task()).status === expected);
    assert.equal((await task()).attempt_count, 1);
    assert.deepEqual(await targets(), [{ status: beforeExecution ? 'CANCELLED' : 'SUCCESS' }]);
    assert.deepEqual(await steps(), beforeExecution ? [] : [{ status: 'SUCCESS' }]);
    assert.equal(calls() - initial, beforeExecution ? 0 : 1);
  }
}
module.exports = { crashBoundaries };
