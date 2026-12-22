const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { once } = require('node:events');
const { withPeer } = require('../../node-management/gateway-fixture.cjs');
const { authorize } = require('../flow-grants.cjs');
const { withClients } = require('../wss-fixture.cjs');
const { preflight, applyBody, change } = require('../module-lifecycle.cjs');
const { scenario, member, taskFinished, eventually } = require('./fixture.cjs');

const update = 'client.configure',
  state = 'client.state';
const capability = { key: update, version: 1 };
const nodes = 3;
async function provision(ctx, register) {
  const { post } = ctx;
  for (const [id, name, action] of [
    [update, '更新配置', true],
    [state, '生效版本', false],
  ]) {
    await post('node-capabilities', {
      id,
      name,
      state: 'PUBLISHED',
      adapter: 'INSTANCE',
      batch: action,
      direction: action ? 'ACTION' : 'REPORT',
      permission: action ? 'OPERATOR' : 'DEVICE',
      fields: [
        { key: 'revision', type: 'integer', min: 1, max: 100, label: '配置版本', required: true },
      ],
    });
  }
  await post('node-types', {
    id: 'screen',
    name: '信息屏',
    categoryId: 'iot',
    state: 'PUBLISHED',
    defaults: [update, state].map((id) => ({ id, version: 1 })),
    summary: [{ id: state, key: 'revision' }],
  });
  const ids = [],
    start = [];
  for (let i = 0; i < nodes; i++) {
    const node = await post('nodes', { name: '门厅屏 ' + i, typeId: 'screen', typeVersion: 1 });
    ids.push(node.id);
    start.push(await register(ctx, { ...node, externalId: 'screen-' + i }, update, state));
  }
  const group = await post('node-groups', { name: '门厅设备', nodeIds: ids });
  return { ids, start, group };
}

async function ack(client, op, frame) {
  const message = {
    messageId: randomUUID(),
    observedAt: Date.now(),
    operationId: op,
    capability,
    ...frame,
  };
  client.send(message);
  const r = await client.read('ACK');
  assert.equal(r.messageId, message.messageId);
  assert.equal(r.disposition, 'APPLIED');
  return message;
}

async function verify({ host, proof, root, sql }) {
  proof.roles = ['ADMIN', 'OPERATOR (project)', 'VIEWER'];
  await withPeer(async (_, trust) =>
    withClients(root, trust, async ({ env, register, capture }) =>
      host(
        env,
        async (admin) => {
          const { ids, start, group } = await provision(admin, register);
          const create = (slug) =>
            admin.post('projects', {
              name: slug,
              slug,
              workspace: { flows: false, delivery: false },
            });
          const project = await create('screen-hall'),
            other = await create('screen-lab');
          const op = await member(admin, 'hallops', 'OPERATOR', [project.id, other.id]);
          const viewer = await member(admin, 'audience', 'VIEWER', [project.id]);
          const grant = await authorize(admin, project.id, {
            subjectId: op.user.id,
            purpose: 'CONTROL',
            ref: { kind: 'NODE_GROUP', module: 'nodes', id: group.id },
            capability: { id: update, version: 1 },
            parameters: { revision: [2, 3] },
          });
          assert.equal(grant.status, 'ACTIVE');
          const path = (id) => 'projects/' + id + '/resources/grants/' + grant.id;
          const own = path(project.id),
            foreign = path(other.id);
          const intent = (revision) => ({
            target: { groupId: group.id },
            capability,
            parameters: { revision },
            policy: { receiptTimeoutSeconds: 50 },
          });
          for (const [user, url, body] of [
            [op, 'node-actions/preview', intent(2)],
            [op, foreign + '/actions/preview', intent(2)],
            [viewer, own + '/actions/preview', intent(2)],
            [op, own + '/actions/preview', intent(4)],
          ])
            await user.call('POST', url, body, 403);
          Object.assign(proof, {
            projectId: project.id,
            otherProject: other.id,
            grantId: grant.id,
            groupId: group.id,
          });
          const all = () => Promise.all(start.map((fn) => fn()));
          let peers = await all();
          const observed = new Set();
          for (const revision of [2, 3]) {
            const plan = await op.call('POST', own + '/actions/preview', intent(revision), 200);
            assert.deepEqual(
              plan.members.map((n) => n.id),
              ids,
            );
            const request = { previewId: plan.previewId, confirmationId: randomUUID() };
            await op.call('POST', foreign + '/actions/execute', request, 403);
            const submit = () => op.post(own + '/actions/execute', request);
            const { taskId } = await submit();
            assert.equal((await submit()).taskId, taskId);
            await op.call('GET', foreign + '/tasks/' + taskId, null, 403);
            await op.call('GET', 'tasks/' + taskId, null, 403);
            const scoped = () => op.get(own + '/tasks/' + taskId);
            const operations = (await scoped()).nodeTargets.map((t) => t.operationId);
            assert.equal(operations.length, nodes);
            await Promise.all(
              peers.map(async (p, i) => {
                const command = await p.read('COMMAND');
                const id = command.operationId;
                assert.equal(id, operations[i]);
                assert.equal(command.externalId, 'screen-' + i);
                assert.deepEqual(command.parameters, { revision });
                assert.ok(!observed.has(id));
                observed.add(id);
                await ack(p, id, { type: 'RECEIPT', status: 'ACCEPTED' });
                await ack(p, id, { type: 'PROGRESS', progress: 25 });
              }),
            );
            if (revision === 2) {
              peers[1].send({
                type: 'RECEIPT',
                messageId: randomUUID(),
                observedAt: Date.now(),
                operationId: operations[0],
                capability,
                status: 'SUCCESS',
              });
              assert.equal((await peers[1].read('ERROR')).code, 403);
              assert.ok((await scoped()).nodeTargets.every((t) => t.status === 'ACCEPTED'));
              const prior = peers[0];
              const ended = once(prior.child, 'exit');
              prior.child.kill('SIGKILL');
              await ended;
              peers[0] = await start[0]();
              assert.notEqual(peers[0].welcome.generation, prior.welcome.generation);
              assert.deepEqual(
                peers[0].welcome.pending.map((v) => v.operationId),
                [operations[0]],
              );
              const drain = await preflight(admin, 'wss', 'DISABLE');
              assert.equal(drain.waiting, nodes);
              const pendingChange = await admin.call(
                'POST',
                'modules/apply',
                applyBody(drain),
                200,
              );
              proof.drainRevision = pendingChange.revision;
              await admin.call('POST', 'node-actions/preview', intent(3), 409);
              assert.ok(!(await admin.get('modules')).enabled.includes('wss'));
            }
            await Promise.all(
              peers.map(async (p, i) => {
                const id = operations[i];
                await ack(p, id, { type: 'PROGRESS', progress: 80 });
                await ack(p, id, { type: 'RECEIPT', status: 'SUCCESS' });
                assert.ok(!p.messages.some((m) => m.type === 'COMMAND'));
              }),
            );
            const result = await taskFinished(admin, taskId);
            assert.equal(result.status, 'SUCCESS');
            assert.deepEqual(
              result.nodeTargets.map((t) => t.progress),
              ids.map(() => 80),
            );
            const status = await scoped();
            assert.equal(status.status, 'SUCCESS');
            assert.deepEqual(
              status.nodeTargets.map((t) => t.nodeId),
              ids,
            );
            const audit = await sql(
              "select id from audit_logs where action='node.action.execute' and resource_id=?",
              taskId,
            );
            assert.equal(audit.length, 1);
            const receipts = [];
            for (const id of operations) {
              const rows = await sql(
                'select message_id as id from node_message_records where operation_id=? and kind=? and disposition=?',
                id,
                'RECEIPT',
                'APPLIED',
              );
              assert.equal(rows.length, 2);
              receipts.push(rows.map((r) => r.id));
              assert.equal(
                (
                  await sql(
                    "select operation_id from node_receipt_evidence where operation_id=? and outcome='SUCCESS' and disposition='APPLIED'",
                    id,
                  )
                ).length,
                1,
              );
            }
            proof['revision' + revision] = { taskId, operations, receipts, auditId: audit[0].id };
            if (revision === 2) {
              await eventually(
                async () => (await admin.get('modules/manage')).current.phase === 'DISABLED',
              );
              await eventually(() => peers.every((p) => p.child.exitCode != null));
              assert.ok(peers.every((p) => !p.messages.some((m) => m.type === 'COMMAND')));
              await admin.call('GET', 'node-wss', null, 404);
              await change(admin, 'wss', 'ENABLE', 'ENABLED');
              const fresh = await all();
              fresh.forEach((p, i) => {
                assert.notEqual(p.welcome.generation, peers[i].welcome.generation);
                assert.equal(p.welcome.pending.length, 0);
              });
              peers = fresh;
            } else {
              await Promise.all(
                peers.map(async (p, i) => {
                  p.send({
                    type: 'REPORT',
                    observedAt: Date.now(),
                    messageId: randomUUID(),
                    capability: { key: state, version: 1 },
                    data: { revision },
                  });
                  await p.read('ACK');
                  const reports = (await admin.get('nodes/' + ids[i] + '/reports')).items;
                  assert.equal(reports.length, 1);
                  assert.equal(reports[0].data.revision, revision);
                  p.send({ type: 'HEARTBEAT' });
                  await p.read('PONG');
                  assert.ok(!p.messages.some((m) => m.type === 'COMMAND'));
                }),
              );
            }
          }
          assert.equal(observed.size, nodes * 2);
          assert.equal(
            (await sql('select operation_id from node_action_targets')).length,
            observed.size,
          );
        },
        false,
        capture,
      ),
    ),
  );
}
scenario('clients', 'iot', verify).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
