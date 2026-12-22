const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { graph, publish } = require('../flow-fixture.cjs');
const { authorize } = require('../flow-grants.cjs');
const { eventually } = require('../fixture.cjs');

function approval() {
  const nodes = [
    ['check', 'START', '复核入口', { start: { allowedSources: ['FLOW_CALL'] } }],
    [
      'gate',
      'FUNCTION',
      '等待现场确认',
      {
        operation: 'CONFIRM',
        confirmation: { role: 'ADMIN', prompt: '确认现场状态', timeoutSeconds: 300 },
      },
    ],
    ['end', 'END', '复核结果'],
  ];
  const edges = [['check', 'gate']];
  for (const outcome of ['CONFIRM', 'REJECT', 'TIMEOUT', 'CANCEL']) {
    const log = 'log-' + outcome;
    nodes.push([log, 'LOG', outcome, { message: outcome }]);
    edges.push(['gate', log, 'CASE:' + outcome], [log, 'end']);
  }
  return graph(nodes, edges, [['check', 'end']]);
}

async function subscribe(ctx, sensor) {
  const { get, call, post } = ctx;
  const project = await post('projects', {
    name: '异常复核',
    slug: 'room',
    workspace: { flows: true, delivery: false },
  });
  const root = 'projects/' + project.id,
    base = root + '/execution-graph';
  const { id: grantId } = await authorize(ctx, project.id, {
    purpose: 'SUBSCRIBE',
    ref: { kind: 'NODE', module: 'nodes', id: sensor.id },
    capability: { id: 'climate.report', version: 1 },
    fields: ['temperature'],
  });
  await publish(ctx, base, approval());
  const ops = root + '/workspace/operations';
  const edit = {
    id: 'op-' + randomUUID(),
    expectedRevision: 0,
    spec: {
      name: '现场确认',
      description: '核实异常原因',
      flowId: 'check',
      version: 1,
      userIds: [(await get('auth/me')).id],
      allowedSources: ['FLOW_CALL'],
      callers: [{ flowId: 'start' }],
      timeoutSeconds: 400,
      maxConcurrent: 1,
    },
  };
  const { contract } = await call('POST', ops + '/check', edit, 200);
  const op = await call('PUT', ops, { ...edit, expectedContract: contract });
  const operationCall = {
    operationId: op.id,
    revision: op.revision,
    parameters: {},
    outputs: op.outputs,
  };
  await publish(
    ctx,
    base,
    graph(
      [
        [
          'start',
          'START',
          '异常处理',
          {
            start: {
              allowedSources: ['RESOURCE_EVENT'],
              scheduling: { mode: 'FIFO', timeoutSeconds: 500 },
            },
          },
        ],
        ['call', 'FLOW_CALL', '调用复核', { stepVersion: 2, operationCall }],
        ['end', 'END', '完成核实'],
      ],
      [
        ['start', 'call'],
        ['call', 'end'],
      ],
    ),
  );
  const { id: propertyRuleId } = await post(
    root + '/resources/grants/' + grantId + '/property-rules',
    {
      enabled: true,
      condition: {
        field: 'temperature',
        mode: 'HIGH',
        threshold: 30,
        recovery: 28,
        durationSeconds: 0,
        reminderSeconds: 1800,
        reentrySeconds: 0,
      },
    },
  );
  const path = base + '/event-triggers';
  const request = {
    id: 'ev-' + randomUUID(),
    rule: {
      name: '持续高温',
      flowId: 'start',
      version: 2,
      grantId,
      propertyRuleId,
      origin: 'PROPERTY',
      eventType: 'property.triggered',
      typeVersion: 1,
      field: 'temperature',
      maxAgeSeconds: 120,
      reentrySeconds: 0,
    },
  };
  const { plan } = await call('POST', path + '/preflight', request, 200);
  const saved = await post(path, { ...request, expectedPlan: plan });
  assert.equal(saved.enabled, true);
  return { base, path, propertyRuleId, consumer: saved.id, operation: op.id };
}

async function observe(ctx, { s, tokens }, value, message) {
  const body = message || {
    messageId: randomUUID(),
    observedAt: Date.now(),
    capability: { key: 'climate.report', version: 1 },
    data: { temperature: value, humidity: 45 },
  };
  const response = await fetch(ctx.origin + '/api/v1/nodes/' + s.id + '/reports', {
    method: 'POST',
    headers: { authorization: 'Bearer ' + tokens[s.id], 'content-type': 'application/json' },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(10000),
  });
  await response.body.cancel();
  assert.equal(response.status, 200);
  return body;
}

async function waiting(ctx, sql, sub) {
  const { base, consumer } = sub;
  const row = await eventually(
    async () =>
      (
        await sql(
          'select run_id,trace_id from flow_event_starts where consumer_id=? order by started_at',
          consumer,
        )
      ).at(-1),
    20000,
  );
  const parent = await eventually(async () => {
    const r = await ctx.get(base + '/runs/' + row.run_id);
    return r.nodes.find((v) => v.nodeId === 'call')?.childRunId && r;
  }, 20000);
  assert.equal(parent.trigger.traceId, row.trace_id);
  const childID = parent.nodes.find((v) => v.nodeId === 'call').childRunId;
  const child = await eventually(async () => {
    const r = await ctx.get(base + '/runs/' + childID);
    return r.status === 'WAITING' && r;
  });
  assert.equal(child.version, 1);
  assert.equal(child.parentRunId, row.run_id);
  assert.equal(child.operation.operationId, sub.operation);
  const scope = child.nodes.find((v) => v.nodeId === 'gate').output.scopeHash;
  assert.ok(scope);
  return { parent: parent.id, child: child.id, scope, trace: row.trace_id };
}

async function prepare(ctx, sql, room) {
  const sub = await subscribe(ctx, room.s);
  const first = await observe(ctx, room, 36);
  const pending = await waiting(ctx, sql, sub);
  const rules = await sql('select rule_id,node_id,revision,state_json from property_rule_states');
  assert.equal(rules.length, 1);
  assert.equal(rules[0].rule_id, sub.propertyRuleId);
  return { sub, first, pending, rules };
}

async function confirm(ctx, sub, pair) {
  const path = sub.base + '/runs/';
  const decision = { expectedScopeHash: pair.scope, decision: 'CONFIRM', reason: '已检查现场' };
  const endpoint = path + pair.child + '/nodes/gate/confirm';
  const confirmed = await ctx.post(endpoint, decision);
  assert.equal(confirmed.nodes.find((v) => v.nodeId === 'gate').output.decision, 'CONFIRM');
  await ctx.call('POST', endpoint, decision, 409);
  for (const id of [pair.child, pair.parent]) {
    await eventually(async () => (await ctx.get(path + id)).status === 'SUCCESS', 20000);
  }
}

async function counts(sql, n) {
  for (const [table, total] of Object.entries({
    flow_event_starts: n,
    project_operation_calls: n,
    execution_flow_runs: n * 2,
    property_rules: 1,
    property_rule_states: 1,
    resource_event_consumers: 1,
  })) {
    assert.equal(Number((await sql('select count(*) as n from ' + table))[0].n), total, table);
  }
  assert.equal(
    (await sql("select id from audit_logs where action='execution-flow.confirmation'")).length,
    n,
  );
}

async function resume(ctx, sql, room, state) {
  const { sub, first, pending, rules } = state;
  assert.deepEqual(
    await sql('select rule_id,node_id,revision,state_json from property_rule_states'),
    rules,
  );
  assert.deepEqual(await waiting(ctx, sql, sub), pending);
  await observe(ctx, room, 36, first);
  await observe(ctx, room, 37);
  await confirm(ctx, sub, pending);
  await counts(sql, 1);
  // Only cooling below the recovery point can enable the next crossing.
  await observe(ctx, room, 26);
  await observe(ctx, room, 33);
  await eventually(
    async () => (await sql('select run_id from flow_event_starts')).length === 2,
    20000,
  );
  const second = await waiting(ctx, sql, sub);
  for (const key of ['parent', 'child', 'trace']) assert.notEqual(second[key], pending[key]);
  await confirm(ctx, sub, second);
  await counts(sql, 2);
}

module.exports = { prepare, resume, counts };
