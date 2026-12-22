const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { waitStatus } = require('./upgrade-fixture.cjs');

// Establish all SSH pins and grants through the pre-node binary. Only the
// historical inspection and release references below are seeded off-line.
async function sourceRoom({ start, previous, hosts, sql }) {
  const ref = { servers: [], environment: randomUUID(), report: randomUUID() };
  await start('source', previous, async ({ post, call, get }) => {
    for (const [i, host] of hosts.entries()) {
      const key = await post('credentials', host.credentialInput);
      const row = await post('servers', {
        name: 'Web-0' + (i + 1),
        host: '127.0.0.1',
        port: host.port,
        username: 'deploy',
        credentialId: key.id,
        hostKeyFingerprint: host.fingerprint,
      });
      ref.servers.push(row.id);
    }
    const [a, b] = ref.servers;
    const group = (name, serverIds) => post('server-groups', { name, serverIds });
    ref.web = (await group('Web 集群', [b, a])).id;
    ref.overlap = (await group('东区', [a])).id;
    ref.project = (await post('projects', { name: '站点发布', slug: 'room-web' })).id;
    const user = await post('users', {
      username: 'limited',
      password: randomUUID(),
      role: 'OPERATOR',
      restricted: true,
    });
    ref.access = 'users/' + user.id + '/access';
    const grant = await get(ref.access);
    await call('PUT', ref.access, {
      revision: grant.revision,
      restricted: true,
      serverIds: [a],
      commandServerIds: [a],
    });
    ref.grant = await get(ref.access);
    assert.deepEqual(ref.grant.commandServerIds, [a]);
    const plan = await post('operation-plans', {
      name: '机房巡检',
      steps: [{ name: '检查', command: 'true' }],
    });
    ref.plan = plan.id;
    const config = {
      name: '定时巡检',
      kind: 'OPERATION_PLAN',
      sourceId: plan.id,
      sourceVersion: 1,
      target: { groupIds: [ref.web] },
      timing: { type: 'INTERVAL', timeZone: 'UTC', intervalSeconds: 3600 },
      requireConfirmation: true,
    };
    const pp = await post('operation-schedules/preview', config);
    ref.schedule = (
      await post('operation-schedules', {
        ...config,
        expectedConfigurationHash: pp.configurationHash,
        enabled: true,
      })
    ).id;
    ref.task = (
      await post('commands/execute', {
        confirmed: true,
        serverIds: [a],
        command: 'printf before-node-upgrade',
      })
    ).id;
    await waitStatus(get, ref.task, 'SUCCESS');
  });
  const [a] = ref.servers;
  await sql(
    'source',
    `insert into environments(id,project_id,name,slug,created_at,updated_at,default_target_selection_json)
 values(?,?,'预发布','pre-release',10,10,?)`,
    [ref.environment, ref.project, JSON.stringify({ groupIds: [ref.web] })],
  );
  const service = randomUUID();
  await sql(
    'source',
    "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'Web 服务','web',10,10)",
    [service, ref.project],
  );
  await sql(
    'source',
    'insert into service_environment_configs(id,service_id,environment_id,created_at,updated_at,target_selection_json) values(?,?,?,10,10,?)',
    [randomUUID(), service, ref.environment, JSON.stringify({ groupIds: [ref.web] })],
  );
  const report = {
    id: ref.report,
    groupId: ref.web,
    groupVersionAtSampling: 0,
    hosts: [{ serverId: a, name: 'Web-01', fields: [{ key: 'kernel', actual: '6.8' }] }],
  };
  await sql(
    'source',
    'insert into configuration_inspections(id,group_id,created_at,summary_json,report_json) values(?,?,10,?,?)',
    [ref.report, ref.web, JSON.stringify({ id: ref.report }), JSON.stringify(report)],
  );
  await start('source', previous, async (ctx) => {
    const { post } = ctx;
    await post('configuration-inspections/baselines/' + ref.web, {
      reportId: ref.report,
      referenceServerId: a,
      expectedVersion: 0,
      confirmed: true,
      fields: ['kernel'],
    });
    await legacyRead(ctx, ref);
  });
  ref.identities = await identities(sql, 'source');
  return ref;
}

async function identities(sql, phase) {
  return sql(
    phase,
    'select id,host,port,credential_id,host_key_fingerprint,automatic_execution_credential_nonce from servers order by name',
  );
}

async function legacyRead(ctx, ref) {
  const { get, post } = ctx;
  const [a, b] = ref.servers;
  assert.deepEqual((await get('server-groups')).find((g) => g.id === ref.web).serverIds, [b, a]);
  assert.deepEqual((await get('server-groups')).find((g) => g.id === ref.overlap).serverIds, [a]);
  assert.deepEqual(await get(ref.access), ref.grant);
  assert.equal((await get('tasks/' + ref.task)).status, 'SUCCESS');
  const results = await get('tasks/' + ref.task + '/targets');
  assert.equal(results.length, 1);
  assert.equal(results[0].serverId, a);
  assert.equal(results[0].status, 'SUCCESS');
  assert.equal(
    (await get('operation-schedules')).find((s) => s.id === ref.schedule).status,
    'ENABLED',
  );
  const project = await get('projects/' + ref.project);
  assert.deepEqual(
    project.environments.find((e) => e.id === ref.environment).defaultTargetSelection.groupIds,
    [ref.web],
  );
  const targets = await post('commands/preview', { environmentIds: [ref.environment] });
  assert.equal(targets.count, 2);
  const baselines = await get('configuration-inspections/baselines');
  assert.ok(
    JSON.stringify(baselines).includes(ref.web) && JSON.stringify(baselines).includes('6.8'),
  );
  const window = await post('maintenance-windows/preview', {
    scopeType: 'GROUP',
    scopeId: ref.web,
  });
  assert.ok(window.revision);
}

async function verifyLegacy(ctx, ref) {
  const { page, post, get } = ctx;
  const [a, b] = ref.servers;
  await legacyRead(ctx, ref);
  const group = await get('node-groups/' + ref.web);
  assert.deepEqual(group.nodeIds, [b, a]);
  assert.equal(group.canControl, true);
  await page.goto('/#/servers?groupId=' + ref.web);
  await page.getByRole('heading', { name: 'Web 集群' }).waitFor();
  await page.goto('/#/servers?serverId=' + a + '&panel=metrics');
  await page.getByRole('button', { name: '资源监控' }).waitFor();
  await page.goto('/#/nodes?nodeId=' + b);
  await page.getByRole('link', { name: '服务器详情与监控' }).waitFor();
  const command = await ctx.call(
    'POST',
    'node-actions/preview',
    {
      target: { groupId: ref.web },
      capability: { key: 'server.exec', version: 1 },
      parameters: { command: 'printf upgraded-node-command' },
    },
    200,
  );
  assert.deepEqual(
    command.members.map((m) => m.id),
    [b, a],
  );
  const result = await post('node-actions/execute', {
    previewId: command.previewId,
    confirmationId: randomUUID(),
  });
  assert.equal(result.taskType, 'COMMAND');
  await waitStatus(get, result.taskId, 'SUCCESS');
  assert.equal((await get('tasks/' + result.taskId + '/targets')).length, 2);
  const scope = { scopeType: 'GROUP', scopeId: ref.web };
  const window = await post('maintenance-windows/preview', scope);
  const startsAt = Date.now() + 3600000;
  const created = await post('maintenance-windows', {
    ...scope,
    revision: window.revision,
    startsAt,
    endsAt: startsAt + 3600000,
    reason: '一号机房维护',
  });
  assert.ok(created.id);
}

module.exports = { sourceRoom, identities, legacyRead, verifyLegacy };
