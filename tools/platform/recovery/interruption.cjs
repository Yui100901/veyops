const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const { installations, eventually } = require('../fixture.cjs');
const { withPeer } = require('../../node-management/gateway-fixture.cjs');
const { powerRoom } = require('../../node-management/action-fixture.cjs');
const { prepare, resume, counts } = require('./rules.cjs');

async function batch(ctx, room, peer) {
  const { get, post, call } = ctx;
  const { a, b, rack } = room;
  const added = await room.device('plug', '后增插座');
  await room.link(added, 'slot-c');
  const input = {
    target: { groupId: rack.id },
    capability: { key: 'power.set', version: 1 },
    parameters: { on: true },
    policy: {
      strategy: 'BATCHED',
      failurePolicy: 'STOP',
      canary: true,
      batchSize: 1,
      maxParallel: 1,
      successPercent: 100,
      receiptTimeoutSeconds: 240,
    },
  };
  const plan = await call('POST', 'node-actions/preview', input, 200);
  assert.equal(plan.batches.length, 2);
  const confirmation = { previewId: plan.previewId, confirmationId: randomUUID() };
  const { taskId } = await post('node-actions/execute', confirmation);
  const task = await room.waitTask(taskId, (t) => t.nodeTargets[0].status === 'ACCEPTED');
  assert.deepEqual(
    task.nodeTargets.map((v) => v.nodeId),
    [a.id, b.id],
  );
  assert.deepEqual(
    task.nodeBatches.map((v) => v.status),
    ['RUNNING', 'PENDING'],
  );
  assert.equal(peer.actions.length, 1);
  const path = 'node-groups/' + rack.id;
  const old = await get(path);
  const patch = {
    name: old.name,
    expectedRevision: old.revision,
    nodeIds: [...old.nodeIds, added.id],
  };
  const impact = await call('POST', path + '/impact', patch, 200);
  await call('PATCH', path + '?impactHash=' + impact.impactHash, patch);
  assert.deepEqual((await get(path)).nodeIds, [a.id, b.id, added.id]);
  return {
    taskId,
    confirmation,
    added: added.id,
    operations: task.nodeTargets.map((n) => n.operationId),
  };
}

async function review(ctx, room, peer, state) {
  const { taskId, confirmation, added, operations } = state;
  const { get, post, call } = ctx;
  const { a, b, rack } = room;
  assert.deepEqual((await get('node-groups/' + rack.id)).nodeIds, [a.id, b.id, added]);
  const task = await eventually(async () => {
    const t = await get('tasks/' + taskId);
    return t.status === 'NEEDS_ATTENTION' && t;
  }, 25000);
  assert.deepEqual(
    task.nodeTargets.map((v) => v.nodeId),
    [a.id, b.id],
  );
  assert.deepEqual(
    task.nodeTargets.map((v) => v.operationId),
    operations,
  );
  assert.deepEqual(
    task.nodeTargets.map((v) => v.status),
    ['NEEDS_ATTENTION', 'CANCELLED'],
  );
  assert.deepEqual(
    task.nodeBatches.map((v) => v.status),
    ['PAUSED', 'CANCELLED'],
  );
  assert.equal((await post('node-actions/execute', confirmation)).taskId, taskId);
  await call('POST', 'node-actions/retry-preview', { sourceTaskId: taskId, nodeIds: [a.id] }, 409);
  const { operationId, nodeId, gatewayId, externalId, capability } = peer.actions[0];
  assert.equal(operationId, operations[0]);
  for (let i = 0; i < 2; i++) {
    const res = await fetch(ctx.origin + '/api/v1/node-actions/' + operationId + '/receipt', {
      method: 'POST',
      headers: {
        authorization: 'Bearer ' + room.tokens[nodeId],
        'content-type': 'application/json',
      },
      body: JSON.stringify({ nodeId, gatewayId, externalId, capability, status: 'SUCCESS' }),
      signal: AbortSignal.timeout(5000),
    });
    assert.equal(res.status, 200);
    assert.equal((await res.json()).data.disposition, 'LATE');
  }
  const current = await get('tasks/' + taskId);
  assert.equal(current.status, 'NEEDS_ATTENTION');
  assert.equal(current.nodeTargets[0].receipts.length, 1);
  assert.equal(peer.actions.length, 1);
}

async function drill(driver) {
  await installations(driver, ['live', 'recovered'], ({ live, recovered }, dir) =>
    withPeer(async (peer, trust) => {
      live.cli('migrate');
      const archive = join(dir, 'suspended');
      let room, flow, task;
      await live.serve(
        trust,
        async (ctx) => {
          live.cli(
            ['serve', '--standalone'],
            { ...trust, PORT: new URL(ctx.origin).port },
            /another (SQLite worker|standalone host)/,
          );
          room = await powerRoom(ctx, peer);
          flow = await prepare(ctx, live.sql, room);
          task = await batch(ctx, room, peer);
          live.cli(['backup', 'create', archive]);
          assert.equal(peer.actions.length, 1);
          assert.equal((await ctx.get('tasks/' + task.taskId)).nodeTargets[0].status, 'ACCEPTED');
        },
        undefined,
        undefined,
        { crashAfterVerify: true },
      );
      recovered.cli(['backup', 'verify', archive]);
      recovered.cli(['backup', 'restore', archive]);
      recovered.cli('migrate');
      // Compare both sides offline. Nothing else may have been dispatched since
      // the backup. Never edit ownership/lease rows to speed up a recovery.
      const evidence = async (db) =>
        db.sql(
          'select operation_id,node_id,status,sent_at from node_action_targets where task_id=? order by position',
          task.taskId,
        );
      const last = await evidence(live);
      assert.equal(peer.actions.length, 1);
      assert.deepEqual(
        last.map((t) => t.status),
        ['ACCEPTED', 'PENDING'],
      );
      assert.deepEqual(await evidence(recovered), last);
      const [{ lease_expires_at }] = await recovered.sql(
        "select lease_expires_at from tasks where id=? and status='RUNNING'",
        task.taskId,
      );
      const remaining = Number(lease_expires_at) - Date.now();
      assert.ok(remaining < 70000);
      console.log(
        'PASS',
        driver,
        'single owner, armed rule, waiting child, accepted canary, added member, SIGKILL and verified snapshot',
      );
      if (remaining > 0) await delay(remaining + 500);
      await recovered.serve(trust, async (ctx) => {
        await review(ctx, room, peer, task);
        await resume(ctx, recovered.sql, room, flow);
      });
      await recovered.serve(trust, async (ctx) => {
        await counts(recovered.sql, 2);
        const current = await ctx.get('tasks/' + task.taskId);
        assert.equal(current.status, 'NEEDS_ATTENTION');
        assert.equal(current.nodeTargets.length, 2);
        assert.equal(current.nodeTargets[0].receipts.length, 1);
        assert.equal(
          (await recovered.sql("select id from audit_logs where action='node.action.dispatch'"))
            .length,
          1,
        );
        assert.equal(peer.actions.length, 1);
      });
      assert.deepEqual(await evidence(live), last);
      console.log(
        'PASS',
        driver,
        'late receipt retained once, no batch expansion or replay, same waiting child, two threshold crossings and two parent-child pairs after restart',
      );
    }),
  );
}

Promise.all(
  (process.argv.length > 2 ? process.argv.slice(2) : ['sqlite', 'postgres']).map(drill),
).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
