const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { scenario, member, pageFor, eventually, taskFinished } = require('./fixture.cjs');
const { bind, sample } = require('../lighting.cjs');
const { lab } = require('../mqtt-fixture.cjs');
const { withClients } = require('../wss-fixture.cjs');
const { authorize } = require('../flow-grants.cjs');
const { graph, publish } = require('../flow-fixture.cjs');

const sensor = 'climate.report',
  cooling = 'cooling.set',
  reading = 'cooling.state',
  power = 'power.set';
const ref = (id) => ({ id, version: 1 });
const cap = (key) => ({ key, version: 1 });
const on = { key: 'on', label: '已开启', type: 'boolean', required: true };
const measured = { key: 'measured', label: '实测已开启', type: 'boolean', required: true };
const temperature = {
  key: 'temperature',
  label: '温度',
  type: 'number',
  unit: '°C',
  required: true,
};

async function devices(ctx, { peer, config, secret, open }, register) {
  const { get, post, call } = ctx;
  for (const [id, name, action] of [
    [sensor, '温度', false],
    [reading, '制冷状态', false],
    [cooling, '制冷', true],
    [power, '通断', true],
  ]) {
    await post('node-capabilities', {
      id,
      name,
      state: 'PUBLISHED',
      adapter: id === power ? 'GATEWAY' : 'INSTANCE',
      direction: action ? 'ACTION' : 'REPORT',
      permission: action ? 'OPERATOR' : 'DEVICE',
      fields: [id === sensor ? temperature : on],
      ...(action && { policy: { automation: true }, result: [measured] }),
    });
  }
  for (const [id, name, keys] of [
    ['sensor', '温度计', [sensor]],
    ['ac', '空调', [cooling, reading]],
    ['plug', '插座', [power]],
  ]) {
    await post('node-types', {
      id,
      name,
      categoryId: 'iot',
      state: 'PUBLISHED',
      defaults: keys.map(ref),
    });
  }
  const key = async (name, apiKey) =>
    (await post('credentials', { type: 'API_KEY', name, secret: { apiKey } })).id;
  const mqtt = await post('node-mqtt', {
    name: '温度采集',
    credentialId: await key('传感器订阅', secret),
    config,
  });
  const relay = await post('node-gateways', {
    name: '插座网关',
    address: peer.address,
    origin: peer.origin,
    credentialId: await key('继电器', peer.token),
    operations: [{ ...ref(power), operation: 'relay.set', parameters: { on: 'enabled' } }],
  });
  const rooms = [];
  for (const [id, externalId] of [
    ['101', 'sensor-a'],
    ['102', 'sensor-b'],
  ]) {
    const create = (typeId, name) =>
      post('nodes', { name: id + ' ' + name, typeId, typeVersion: 1 });
    const temp = await create('sensor', '温度计'),
      ac = await create('ac', '空调'),
      plug = await create('plug', '插座');
    await bind(ctx, { id: temp.id }, sensor, [
      { endpointId: mqtt.id, externalId, purpose: 'REPORT' },
    ]);
    const connect = await register(ctx, { ...ac, externalId: 'ac-' + id }, cooling, reading);
    const path = 'nodes/' + plug.id;
    await call(
      'POST',
      path + '/gateway',
      {
        gatewayId: relay.id,
        externalId: 'plug-' + id,
        expectedRevision: (await get(path)).revision,
      },
      200,
    );
    const { token } = await call(
      'POST',
      path + '/identities',
      {
        ...ref(power),
        purpose: 'RECEIPT',
        action: 'ISSUE',
        expectedRevision: (await get(path)).revision,
      },
      200,
    );
    rooms.push({ id, temp, ac, plug, connect, token });
  }
  await eventually(async () => (await get('node-mqtt'))[0].health.state === 'ONLINE', 18000);
  for (const [i, room] of rooms.entries())
    room.transmitter = await open(i === 0 ? 'sensor-a' : 'sensor-b');
  return rooms;
}

const role = (id, name, key, operations, fields) => ({
  id,
  name,
  kind: 'NODE',
  operations,
  min: 1,
  max: 1,
  capability: ref(key),
  ...fields,
});
const roles = [
  role('temp', '温度计', sensor, ['SUBSCRIBE', 'READ'], { outputs: { temperature: 'number' } }),
  role('ac', '空调', cooling, ['AUTOMATE'], { inputs: { on: 'boolean' } }),
  role('plug', '插座', power, ['AUTOMATE'], { inputs: { on: 'boolean' } }),
];

async function permissions(ctx, rooms, project, ruleId) {
  const { post, get, call } = ctx;
  const group = await post('node-groups', { name: '温度计', nodeIds: rooms.map((r) => r.temp.id) });
  const permit = (id, purpose, key, extra, kind = 'NODE') =>
    authorize(ctx, project.id, {
      purpose,
      ref: { id, kind, module: 'nodes' },
      capability: ref(key),
      ...extra,
    });
  const subscribe = await permit(
    group.id,
    'SUBSCRIBE',
    sensor,
    { fields: ['temperature'] },
    'NODE_GROUP',
  );
  const owner = (await get('auth/me')).id;
  const instances = [];
  for (const { id, temp, ac, plug } of rooms) {
    const read = await permit(temp.id, 'READ', sensor, { fields: ['temperature'] });
    const auto = async (nodeId, key) => ({
      nodeId,
      grantIds: [
        (
          await permit(nodeId, 'AUTOMATE', key, {
            ruleId,
            entryId: 'start',
            parameters: { on: [true] },
          })
        ).id,
      ],
    });
    instances.push({
      id,
      name: '机房 ' + id,
      userIds: [owner],
      bindings: {
        temp: { nodeId: temp.id, grantIds: [subscribe.id, read.id] },
        ac: await auto(ac.id, cooling),
        plug: await auto(plug.id, power),
      },
    });
  }
  const path = 'projects/' + project.id + '/workspace/scenes';
  const spec = { roles, instances };
  const wrong = structuredClone(spec);
  wrong.instances[1].bindings.temp = wrong.instances[0].bindings.temp;
  await call('POST', path + '/preview', { expectedRevision: 0, spec: wrong }, 409);
  const body = { expectedRevision: 0, spec };
  const { impact } = await call('POST', path + '/preview', body, 200);
  await call('PUT', path, { ...body, expectedImpact: impact });
  return subscribe.id;
}

function definition() {
  const action = (id, key) => [
    id,
    'RESOURCE_ACTION',
    id === 'ac' ? '打开空调' : '接通插座',
    {
      resourceAction: {
        roleId: id,
        capability: cap(key),
        parameters: { on: true },
        timeoutSeconds: 60,
      },
    },
  ];
  const steps = [
    [
      'start',
      'START',
      '机房过热',
      {
        start: {
          allowedSources: ['RESOURCE_EVENT'],
          scheduling: { mode: 'FIFO', timeoutSeconds: 300 },
        },
      },
    ],
    [
      'query',
      'READ_PROPERTY',
      '核查室温',
      { resourceQuery: { roleId: 'temp', field: 'temperature', maxAgeSeconds: 120 } },
    ],
    [
      'alert',
      'OPEN_ALERT',
      '高温告警',
      { resourceSignal: { ruleKey: 'hot', queryId: 'query', title: '机房过热' } },
    ],
    action('ac', cooling),
    action('plug', power),
    ['end', 'END', '已核实'],
  ];
  return graph(
    steps,
    steps.slice(1).map(([id], i) => [steps[i][0], id]),
  );
}

async function configure(ctx, rooms, proof) {
  const { get, call, post } = ctx;
  const project = await post('projects', {
    name: '双机房',
    slug: 'rooms',
    workspace: { flows: true, delivery: false },
  });
  const projectPath = 'projects/' + project.id,
    base = projectPath + '/execution-graph';
  const id = 'ev-' + randomUUID(),
    grantId = await permissions(ctx, rooms, project, id);
  await publish(ctx, base, definition());
  const path = base + '/event-triggers';
  const { publishedVersion: version } = await get(path);
  assert.ok(version);
  const { id: propertyRuleId } = await post(
    projectPath + '/resources/grants/' + grantId + '/property-rules',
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
  const request = {
    id,
    rule: {
      name: '房间自动降温',
      flowId: 'start',
      roleId: 'temp',
      version,
      grantId,
      propertyRuleId,
      origin: 'PROPERTY',
      eventType: 'property.triggered',
      typeVersion: 1,
      field: 'temperature',
      maxAgeSeconds: 120,
      reentrySeconds: 1,
    },
  };
  const { plan } = await call('POST', path + '/preflight', request, 200);
  const saved = await post(path, { ...request, expectedPlan: plan });
  assert.equal(saved.enabled, true);
  for (const endpoint of ['preview', 'run-defaults', 'run']) {
    const req = { version };
    if (endpoint !== 'preview') req.idempotencyKey = randomUUID();
    if (endpoint === 'run') req.expectedConfigurationHash = 'a'.repeat(64);
    await call('POST', base + '/flows/start/' + endpoint, req, 403);
  }
  const viewer = await member(ctx, 'plantviewer', 'VIEWER', [project.id]);
  await viewer.call('POST', path + '/preflight', request, 403);
  await pageFor(ctx, async (page) => {
    await page.goto('/#/projects');
    const card = page.locator('.project-flow-list li').filter({ hasText: '机房过热' }).first();
    await card.waitFor({ state: 'attached' });
    await card.evaluate((el) => {
      const d = el.closest('details');
      if (d) d.open = true;
    });
    await card.getByRole('link', { name: /已禁手动/ }).click();
    await page.getByRole('region', { name: '模拟执行链' }).waitFor();
    assert.equal(await page.locator('.graph-run-form').count(), 0);
  });
  Object.assign(proof, { projectId: project.id, version, grantId, propertyRuleId, ruleId: id });
  return base;
}

// Each frame has an explicitly chosen observation time. Historical messages
// must remain available for inspection without opening a new alert cycle.
async function transmit(ctx, room, value, late = false) {
  const frame = sample(
    randomUUID(),
    value,
    late ? { historical: true, observedAt: Date.now() - 3600000 } : {},
  );
  const publish = () => room.transmitter.publish(frame);
  assert.ok(await publish());
  assert.ok(await publish());
  await eventually(async () => {
    const reports = (await ctx.get('nodes/' + room.temp.id + '/reports')).items;
    const matches = reports.filter((r) => r.messageId === frame.messageId);
    if (!matches.length) return false;
    assert.equal(matches.length, 1);
    assert.equal(matches[0].data.temperature, value);
    if (late) assert.ok(matches[0].historical);
    return true;
  });
  return frame.messageId;
}

async function outcome(ctx, sql, node, taskId, op, channel) {
  const task = await taskFinished(ctx, taskId);
  assert.equal(task.status, 'SUCCESS');
  assert.equal(task.nodeTargets.length, 1);
  const [t] = task.nodeTargets;
  assert.equal(t.operationId, op);
  assert.equal(t.nodeId, node.id);
  assert.equal(t.protocol, channel);
  assert.equal(t.result.measured, true);
  assert.equal(t.receipts.length, 1);
  assert.equal(t.receipts[0].outcome, 'SUCCESS');
  assert.equal(t.receipts[0].disposition, 'APPLIED');
  const audit = await sql(
    "select id from audit_logs where resource_id=? and action='node.action.receipt'",
    op,
  );
  assert.equal(audit.length, 1);
  return {
    taskId,
    nodeId: node.id,
    operationId: op,
    receiptAt: t.receipts[0].receivedAt,
    auditId: audit[0].id,
  };
}
async function exercise(ctx, rooms, peer, base, sql, proof) {
  const { get } = ctx;
  const starts = () =>
    sql(
      'select event_id,source_id,run_id from flow_event_starts where consumer_id=? order by started_at',
      proof.ruleId,
    );
  const runs = () => sql('select id from execution_flow_runs where project_id=?', proof.projectId);
  const actions = () => sql('select operation_id from node_action_targets');
  const [east, west] = rooms;
  proof.backfill = await transmit(ctx, west, 39, true);
  await transmit(ctx, west, 25);
  await transmit(ctx, east, 25);
  assert.deepEqual(await starts(), []);
  assert.deepEqual(await runs(), []);
  assert.deepEqual(await actions(), []);
  assert.deepEqual(await sql("select id from resource_events where origin='PROPERTY'"), []);
  for (const r of rooms) r.client = await r.connect();
  const notify = async () =>
    (await get('notifications')).items.filter(
      (n) => n.stage === 'FLOW' && JSON.stringify(n).includes('机房过热'),
    );
  const evidence = [];
  for (const [i, room] of rooms.entries()) {
    const other = rooms[1 - i];
    const { client, id } = room;
    const temperature = 34 + i;
    const message = await transmit(ctx, room, temperature);
    const origin = await eventually(
      async () => (await starts()).find((s) => s.source_id === room.temp.id),
      19000,
    );
    assert.equal((await starts()).length, i + 1);
    const path = base + '/runs/' + origin.run_id;
    const step = (run, id) => run.nodes.find((n) => n.nodeId === id);
    const ac = await client.read('COMMAND');
    assert.equal(ac.externalId, 'ac-' + id);
    assert.equal(ac.capability.key, cooling);
    assert.deepEqual(ac.parameters, { on: true });
    assert.ok(!other.client.messages.some((m) => m.type === 'COMMAND'));
    const feedback = async (data) => {
      client.send({
        type: 'RECEIPT',
        messageId: randomUUID(),
        observedAt: Date.now(),
        capability: cap(cooling),
        operationId: ac.operationId,
        ...data,
      });
      assert.equal((await client.read('ACK')).disposition, 'APPLIED');
    };
    await feedback({ status: 'ACCEPTED' });
    assert.equal(peer.actions.length, i);
    client.send({
      type: 'REPORT',
      capability: cap(reading),
      observedAt: Date.now(),
      messageId: randomUUID(),
      data: { on: true },
    });
    await client.read('ACK');
    assert.equal((await get('nodes/' + room.ac.id + '/reports')).items[0].data.on, true);
    await feedback({ status: 'SUCCESS', result: { measured: true } });
    const plug = await eventually(() => peer.actions[i], 16000);
    assert.equal(plug.externalId, 'plug-' + id);
    assert.equal(plug.nodeId, room.plug.id);
    assert.deepEqual(plug.parameters, { enabled: true });
    const { operationId, nodeId, gatewayId, externalId, capability } = plug;
    const receipt = async (token, want) => {
      const res = await fetch(ctx.origin + '/api/v1/node-actions/' + operationId + '/receipt', {
        method: 'POST',
        headers: { authorization: 'Bearer ' + token, 'content-type': 'application/json' },
        body: JSON.stringify({
          nodeId,
          gatewayId,
          externalId,
          capability,
          status: 'SUCCESS',
          result: { measured: true },
        }),
      });
      assert.equal(res.status, want);
      return (await res.json()).data;
    };
    await receipt(other.token, 401);
    for (let j = 0; j < 2; j++)
      assert.equal((await receipt(room.token, 200)).disposition, 'APPLIED');
    const run = await eventually(async () => {
      const current = await get(path);
      return !['RUNNING', 'PENDING', 'WAITING'].includes(current.status) && current;
    }, 16000);
    assert.equal(run.status, 'SUCCESS');
    assert.equal(run.simplified.scene.id, id);
    assert.equal(step(run, 'query').output.number, temperature);
    const signal = step(run, 'alert').output;
    assert.equal(signal.delivered, 1);
    assert.ok(signal.alertId);
    const cycle = await sql(
      'select source_id,opened_run from resource_alert_cycles where id=?',
      signal.alertId,
    );
    assert.equal(cycle[0].source_id, room.temp.id);
    assert.equal(cycle[0].opened_run, run.id);
    const inbox = (await notify()).filter((n) => JSON.stringify(n).includes(run.id));
    assert.equal(inbox.length, 1);
    evidence.push({
      room: id,
      message,
      eventId: origin.event_id,
      runId: run.id,
      alertId: signal.alertId,
      noticeId: inbox[0].id,
      ac: await outcome(ctx, sql, room.ac, step(run, 'ac').taskId, ac.operationId, 'WSS'),
      plug: await outcome(ctx, sql, room.plug, step(run, 'plug').taskId, operationId, 'GATEWAY'),
    });
    await transmit(ctx, room, 26);
    await transmit(ctx, room, 41, true);
    await Promise.all(
      rooms.map(async (r) => {
        r.client.send({ type: 'HEARTBEAT' });
        await r.client.read('PONG');
        assert.ok(!r.client.messages.some((m) => m.type === 'COMMAND'));
      }),
    );
    assert.equal((await actions()).length, 2 * (i + 1));
  }
  assert.equal((await notify()).length, 2);
  assert.equal(peer.actions.length, 2);
  assert.equal((await starts()).length, 2);
  assert.equal((await runs()).length, 2);
  assert.equal(
    (
      await sql(
        "select id from resource_events where origin='PROPERTY' and event_type='property.triggered'",
      )
    ).length,
    2,
  );
  assert.equal(
    (
      await sql(
        "select id from resource_events where origin='PROPERTY' and event_type='property.recovered'",
      )
    ).length,
    2,
  );
  proof.rooms = evidence;
}

async function verify({ host, root, proof, sql, preset }) {
  proof.roles = ['ADMIN', 'VIEWER (project)', 'AUTOMATE', 'SUBSCRIBE', 'READ'];
  const custom =
    preset === 'iot' ? { transport: 'TLS' } : { transport: 'WSS', path: '/service/mqtt' };
  proof.broker = custom.transport;
  await lab(root, custom, async (broker) =>
    withClients(root, broker.trust, async ({ env, register, capture }) =>
      host(
        env,
        async (ctx, catalog) => {
          if (preset === 'iot') assert.ok(!catalog.enabled.includes('delivery'));
          const rooms = await devices(ctx, broker, register);
          const base = await configure(ctx, rooms, proof);
          await exercise(ctx, rooms, broker.peer, base, sql, proof);
        },
        false,
        capture,
      ),
    ),
  );
}
scenario('room', 'iot', verify).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
