const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');

// Nest accepts graph submissions with its worker disabled. Go owns the command
// lease in both databases, including SQLite's single-worker deployment.
async function verifyDeliverySlots({ app, db, cookie, json, eventually, shared, ids }) {
  const status = async (id) =>
    (await db.selectFrom('tasks').select('status').where('id', '=', id).executeTakeFirstOrThrow())
      .status;
  const base = (await app.getUrl()) + '/api/v1';
  const post = async (path, body) => {
    const response = await fetch(base + path, {
      method: 'POST',
      headers: { cookie, 'content-type': 'application/json' },
      body: JSON.stringify(body),
    });
    const value = await response.json();
    assert.ok(response.ok, path + ' ' + JSON.stringify(value));
    return value.data;
  };
  const {
    SystemSettingsService,
  } = require('../../apps/api/dist/modules/system/system-settings.service');
  const admin = await db
    .selectFrom('users')
    .select('id')
    .where('username', '=', 'root')
    .executeTakeFirstOrThrow();
  const settings = app.get(SystemSettingsService);
  const defaults = await settings.get();
  await settings.update({ maxConcurrentFlowsPerServer: 1 }, admin.id);
  const command = (serverId, command) =>
    json('/commands/execute', { serverIds: [serverId], command, confirmed: true });
  const held = await command(ids[0], 'fixture-delivery-hold');
  await eventually(
    async () =>
      (
        await db
          .selectFrom('task_targets')
          .select('status')
          .where('task_id', '=', held.id)
          .executeTakeFirstOrThrow()
      ).status === 'RUNNING',
  );

  const path = '/operation-plans/' + shared.id;
  const input = { confirmed: true, serverIds: [ids[0]], version: shared.version };
  const preview = await post(path + '/preview', input);
  const confirmation = {
    ...input,
    expectedConfigurationHash: preview.graph.configurationHash,
    idempotencyKey: randomUUID(),
  };
  const batch = await post(path + '/run', confirmation);
  const runId = batch.runs[0].runId;
  const flow = () =>
    db
      .selectFrom('execution_flow_runs')
      .select(['status', 'execution_admitted_at', 'execution_server_id'])
      .where('id', '=', runId)
      .executeTakeFirstOrThrow();
  assert.deepEqual(await flow(), {
    status: 'QUEUED',
    execution_admitted_at: null,
    execution_server_id: ids[0],
  });

  const waiting = await command(ids[0], 'fixture-delivery-output');
  await json('/tasks/' + held.id + '/cancel', {});
  await eventually(async () => ['CANCELLED', 'NEEDS_ATTENTION'].includes(await status(held.id)));
  await post(path + '/run', confirmation); // Retry the same confirmed run to advance the graph.
  assert.notEqual((await flow()).execution_admitted_at, null);
  const other = await command(ids[1], 'fixture-delivery-output');
  await eventually(async () => (await status(other.id)) === 'FAILED');
  assert.equal(await status(waiting.id), 'PENDING');
  await post('/projects/' + batch.projectId + '/execution-graph/runs/' + runId + '/cancel', {});
  await eventually(async () => (await status(waiting.id)) === 'SUCCESS');
  await settings.update(
    { maxConcurrentFlowsPerServer: defaults.maxConcurrentFlowsPerServer },
    admin.id,
  );
  console.log(
    db.getExecutor().adapter.constructor.name,
    'Nest graph and Go command shared a FIFO host slot',
  );
}
module.exports = { verifyDeliverySlots };
