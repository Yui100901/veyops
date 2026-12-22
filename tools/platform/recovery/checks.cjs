const assert = require('node:assert/strict');
const { createHash } = require('node:crypto');

// Compare only pre-existing columns. Never export encrypted inputs,
// device tokens, hashes, credential records or backup locations to CI.
const history = {
  nodes: 'select id,server_id,type_id,type_version,name,state from nodes order by id',
  groups:
    'select group_id,node_id,sort_order,created_at from node_group_members order by group_id,sort_order',
  identities:
    'select node_id,capability_id,capability_version,purpose,digest,status,revision from node_identities order by node_id,purpose',
  gateway:
    'select node_id,gateway_id,external_id,revision from node_gateway_devices order by node_id',
  credentials: 'select id,type,ciphertext,nonce,auth_tag,status from credentials order by id',
  servers:
    'select id,credential_id,host_key_fingerprint,automatic_execution_credential_nonce from servers order by id',
  versions:
    'select id,graph_id,version,source_revision,definition_json from execution_graph_versions order by id',
  runs: 'select id,project_id,flow_id,version,created_by,status,finished_at,configuration_hash from execution_flow_runs order by id',
  approvals:
    "select key,value_json from system_settings where key like 'release-request:%' order by key",
  artifacts:
    'select id,project_id,artifact_definition_id,graph_run_id,server_id,storage_type,physical_key,physical_json,checksum from artifacts order by id',
  targets:
    'select operation_id,node_id,task_id,position,status,receipt_hash,retry_task_id from node_action_targets order by operation_id',
  receipts:
    'select operation_id,receipt_hash,received_at,disposition,outcome from node_receipt_evidence order by operation_id,receipt_hash',
  audit:
    "select id,user_id,action,resource_id from audit_logs where action in ('node.action.receipt','node.action.execute','release.request','release.execute','release.approve') order by id",
};
function digest(rows) {
  return createHash('sha256').update(JSON.stringify(rows)).digest('hex');
}
async function snapshot({ sql }) {
  const hashes = {};
  for (const [name, query] of Object.entries(history)) {
    const records = await sql(query);
    assert.ok(records.length > 0, name + ' is empty');
    hashes[name] = digest(records);
  }
  return hashes;
}

async function ledger({ sql }, version = 21) {
  const rows = await sql(
    'select id,version_id,is_applied,tstamp from goose_db_version order by id',
  );
  assert.deepEqual(
    rows.map((v) => Number(v.version_id)),
    Array.from({ length: version + 1 }, (_, i) => i),
  );
  assert.ok(rows.every((r) => r.is_applied === true || Number(r.is_applied) === 1));
  return digest(rows);
}

async function credentialUses(ctx, sql) {
  const credentials = await sql('select id from credentials order by id');
  const result = {};
  for (const { id } of credentials) {
    const usage = await ctx.get('credentials/' + id + '/usage');
    assert.ok(usage.total > 0);
    result[id] = usage.items
      .map(({ key, group, state, paths }) => ({ key, group, state, paths: paths.slice().sort() }))
      .sort((a, b) => a.key.localeCompare(b.key));
  }
  return result;
}

async function verify(ctx, copy, ref, current = true) {
  const { release: r, room, mixed, confirmation, ops, taskId } = ref;
  const { get, post } = ctx;
  const { s, a, b } = room;
  const named = await get('node-groups/' + mixed.id);
  assert.deepEqual(named.nodeIds, [s.id, r.serverId, a.id]);
  assert.ok(!named.canControl && named.blockedReasons.includes('MIXED_TYPES'));
  assert.deepEqual((await get('node-groups/' + room.rack.id)).nodeIds, [a.id, b.id]);
  assert.deepEqual(await get(r.access), r.grant);
  const audit = await copy.sql(
    "select action from audit_logs where resource_id=? and resource_type='release-approval' order by action",
    r.approvalId,
  );
  assert.deepEqual(
    audit.map((v) => v.action),
    ['release.approve', 'release.execute', 'release.request'],
  );
  const approver = (await get('access/approvals')).items.find((v) => v.id === r.approvalId);
  assert.equal(approver.status, 'EXECUTED');
  assert.equal(approver.runId, r.runId);
  const run = await get(r.path + '/runs/' + r.runId);
  assert.equal(run.status, 'SUCCESS');
  assert.equal(run.version, r.version);
  assert.equal((await get(r.path)).publishedVersion, r.version);
  const artifact = await get('artifacts/' + r.artifactId);
  assert.deepEqual(
    artifact.instances.map((v) => v.id),
    [r.artifactId],
  );
  const task = await get('tasks/' + taskId);
  assert.equal(task.status, 'SUCCESS');
  assert.deepEqual(
    task.nodeTargets.map((v) => v.operationId),
    ops,
  );
  for (const t of task.nodeTargets) {
    assert.equal(t.receipts.length, 1);
    assert.equal(t.receipts[0].outcome, 'SUCCESS');
    assert.equal(t.receipts[0].disposition, 'APPLIED');
  }
  assert.equal((await post('node-actions/execute', confirmation)).taskId, taskId);
  assert.deepEqual(await credentialUses(ctx, copy.sql), ref.uses);
  if (current) {
    const routes = async (id) => (await get('nodes/' + id + '/routes')).items[0].routes;
    assert.equal((await routes(r.serverId))[0].protocol, 'SSH');
    assert.equal((await routes(s.id))[0].protocol, 'HTTPS');
    for (const [device, slot] of [
      [a, 'slot-a'],
      [b, 'slot-b'],
    ]) {
      const route = (await routes(device.id))[0];
      assert.equal(route.endpointId, room.gateway.id);
      assert.equal(route.externalId, slot);
    }
    assert.deepEqual(await copy.sql('select id from project_resource_grants'), []);
    assert.deepEqual(
      await copy.sql(
        'select id from servers where automatic_execution_credential_nonce is not null',
      ),
      [],
    );
  }
}
module.exports = { verify, credentialUses, ledger, snapshot };
