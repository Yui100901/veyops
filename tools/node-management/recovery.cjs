const assert = require('node:assert/strict');
const { setTimeout: delay } = require('node:timers/promises');
const { waitStatus } = require('./upgrade-fixture.cjs');
const { identities } = require('./legacy-room.cjs');

async function restoreInFlight(room, ref, state, records) {
  const { restore, start, sql, driver, previous, current, cli, peer, hosts } = room;
  const { archive, op, pending, initial, request } = records;
  restore('restore', current, archive);
  // The old migrator must fail closed on the new copy. Never run an old Worker on it.
  assert.throws(
    () => cli('restore', previous, 'migrate'),
    /differs from frozen baseline|unknown goose migration ledger/,
  );
  room.rejectLegacyHost('restore');
  cli('restore', current, 'check-standalone');
  const rows = await sql(
    'restore',
    `select t.lease_expires_at,x.operation_id from tasks t join node_action_targets x on x.task_id=t.id
 where t.id=? and t.status='RUNNING' and x.status='ACCEPTED'`,
    [pending.taskId],
  );
  assert.equal(rows.length, 1);
  assert.equal(rows[0].operation_id, op.operationId);
  const remaining = Number(rows[0].lease_expires_at) - Date.now();
  assert.ok(remaining < 70000);
  console.log(
    'PASS',
    driver,
    'offline handoff preserved in-flight evidence, waiting for the original lease to expire',
  );
  // Let both the SQLite writer and task leases elapse without modifying the snapshot.
  if (remaining > 0) await delay(remaining + 250);
  await start('restore', current, async ({ get, origin, call, page, fit, snap, post }) => {
    await waitStatus(get, pending.taskId, 'NEEDS_ATTENTION', 25000);
    const task = await get('tasks/' + pending.taskId);
    assert.equal(task.sourceTaskId, initial.taskId);
    assert.equal(task.nodeTargets[0].operationId, op.operationId);
    assert.equal(task.nodeTargets[0].canRetry, undefined);
    assert.equal((await get('tasks/' + initial.taskId)).nodeTargets[1].retryTaskId, pending.taskId);
    assert.equal(
      (await call('POST', 'node-actions/confirmation', request, 200)).taskId,
      pending.taskId,
    );
    assert.equal((await post('node-actions/execute', request)).taskId, pending.taskId);
    await call(
      'POST',
      'node-actions/retry-preview',
      { sourceTaskId: pending.taskId, nodeIds: [op.nodeId] },
      409,
    );
    assert.equal((await get('node-groups/' + state.full.id)).members.length, 5);
    assert.equal((await get('node-groups/' + state.rack.id)).canControl, false);
    assert.equal(
      (await get('operation-schedules')).find((s) => s.id === ref.schedule).status,
      'PAUSED',
    );
    assert.deepEqual(await get(ref.access), ref.grant);
    const reports = await get('nodes/' + state.s.id + '/reports');
    assert.equal(reports.items.length, 4);
    assert.equal(reports.series[0].data.temperature, 23.6);
    const { nodeId, gatewayId, externalId, capability } = op;
    for (let i = 0; i < 2; i++) {
      const res = await fetch(origin + '/api/v1/node-actions/' + op.operationId + '/receipt', {
        method: 'POST',
        headers: {
          Authorization: 'Bearer ' + state.tokens[nodeId],
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({ nodeId, gatewayId, externalId, capability, status: 'SUCCESS' }),
      });
      assert.equal(res.status, 200);
      assert.equal((await res.json()).data.disposition, 'LATE');
    }
    const after = await get('tasks/' + pending.taskId);
    assert.equal(after.status, 'NEEDS_ATTENTION');
    assert.equal(after.nodeTargets[0].receipts.length, 1);
    await page.goto('/#/tasks/' + pending.taskId);
    await page.getByRole('button', { name: '核实结果' }).waitFor();
    await page.locator('article summary').click();
    await page.getByText(/迟到，未改变结论/).waitFor();
    await fit();
    await snap('440-' + driver + '-restore');
    const audit = await sql('restore', 'select action,details_json from audit_logs');
    const payloads = await sql(
      'restore',
      'select payload_json,result_json,error_summary from tasks',
    );
    const visible = JSON.stringify([
      audit,
      payloads,
      after,
      await page.locator('main').innerText(),
    ]);
    for (const secret of [
      peer.token,
      ...Object.values(state.tokens),
      ...hosts.map((h) => h.credentialInput.secret.password),
    ]) {
      assert.ok(
        secret && !visible.includes(secret),
        'sensitive value in task, screen or audit metadata',
      );
    }
    await call(
      'POST',
      'node-actions/' + op.operationId + '/resolve',
      { outcome: 'SUCCESS', note: '现场核对设备状态与迟到回执一致' },
      200,
    );
    assert.equal((await get('tasks/' + pending.taskId)).status, 'SUCCESS');
    assert.equal((await get('node-groups/' + state.rack.id)).canControl, true);
  });
  assert.deepEqual(await identities(sql, 'restore'), ref.identities);
  assert.equal(peer.actions.length, 3);
  assert.equal(new Set(peer.actions.map((x) => x.operationId)).size, 3);
  cli('restore', current, 'check-standalone');
  console.log(
    'PASS',
    driver,
    'no redispatch after restore, grants, retry lineage, telemetry, duplicate late receipts, redaction and audited resolution',
  );
}
module.exports = { restoreInFlight };
