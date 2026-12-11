const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { setTimeout: delay } = require('node:timers/promises');

async function handoff({ app, db, gateway, server, cookie, dispatched }) {
  const { TaskWorkerService } = require('../../apps/api/dist/modules/tasks/task-worker.service');
  const worker = app.get(TaskWorkerService);
  const ts = await app.getUrl();
  const post = async (origin, path, body) => {
    const r = await fetch(origin + '/api/v1/commands/' + path, {
      method: 'POST',
      headers: { cookie, 'content-type': 'application/json' },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(5000),
    });
    assert.ok(r.ok, path + ' returned ' + r.status);
    return (await r.json()).data;
  };
  const serverIds = [server.id];
  const { targetHash } = await post(gateway.origin, 'preview', { serverIds });
  const input = (command) => ({
    serverIds,
    command,
    confirmed: true,
    expectedTargetHash: targetHash,
    confirmationId: randomUUID(),
  });
  const state = (id) =>
    db
      .selectFrom('tasks')
      .select(['status', 'error_summary', 'attempt_count'])
      .where('id', '=', id)
      .executeTakeFirstOrThrow();
  const until = async (check) => {
    const deadline = Date.now() + 90000;
    while (!(await check())) {
      assert.ok(Date.now() < deadline, 'Timed out waiting for handoff');
      await delay(100);
    }
  };
  const done = input('fixture-output'),
    uncertain = input('fixture-pending');
  const completed = await post(gateway.origin, 'execute', done);
  await until(async () => (await state(completed.id)).status === 'SUCCESS');
  const pending = await post(gateway.origin, 'execute', uncertain);
  await until(() => dispatched.some(([, command]) => command === 'fixture-pending'));
  await gateway.stop('SIGKILL');
  try {
    // Leave real leases intact. The previous backend must wait for ownership
    // and reconcile the missing receipt without repeating the remote request.
    worker.start();
    assert.equal((await post(ts, 'execute', done)).id, completed.id);
    assert.equal((await post(ts, 'execute', uncertain)).id, pending.id);
    await until(async () => (await state(pending.id)).status === 'NEEDS_ATTENTION');
    const unknown = await state(pending.id);
    assert.equal(unknown.attempt_count, 1);
    assert.ok(unknown.error_summary);
    const late = await db
      .selectFrom('task_steps')
      .select('status')
      .where('task_id', '=', pending.id)
      .execute();
    assert.deepEqual(late, [{ status: 'NEEDS_ATTENTION' }]);
    const fresh = input('fixture-output');
    const next = await post(ts, 'execute', fresh);
    await until(async () => (await state(next.id)).status === 'SUCCESS');
    await worker.shutdown();
    await gateway.start();
    assert.equal((await post(gateway.origin, 'execute', fresh)).id, next.id);
    assert.equal((await post(gateway.origin, 'execute', uncertain)).id, pending.id);
    assert.deepEqual(
      dispatched.map(([, cmd]) => cmd),
      ['fixture-output', 'fixture-pending', 'fixture-output'],
    );
    assert.equal((await state(completed.id)).attempt_count, 1);
    assert.equal((await state(next.id)).attempt_count, 1);
    console.log(
      'Worker handoff passed: completed and uncertain operations retain one dispatch; newly accepted work survives handback.',
    );
  } finally {
    await worker.shutdown();
  }
}
module.exports = { handoff };
