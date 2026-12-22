// Exercise independent SSH listeners and host identities. No command string
// received over SSH is ever evaluated. Each listener is a single synthetic host.
const assert = require('node:assert/strict');
const { randomUUID, createHash } = require('node:crypto');
const { once } = require('node:events');
const { setTimeout: delay } = require('node:timers/promises');
const { Server, utils } = require('ssh2');
const { scenario, member, pageFor, taskFinished, eventually } = require('./fixture.cjs');

const policy = {
  strategy: 'BATCHED',
  canary: true,
  batchSize: 20,
  maxParallel: 4,
  successPercent: 95,
  failurePolicy: 'CONTINUE',
};
const sizes = [1, 20, 20, 20, 20, 19];
const action = (groupId, command) => ({
  target: { groupId },
  capability: { key: 'server.exec', version: 1 },
  parameters: { command, timeoutSeconds: 120 },
  policy,
});

async function fleet(work) {
  const password = randomUUID();
  const peers = [],
    sockets = new Set(),
    hits = new Map(),
    held = new Map(),
    finished = new Set(),
    faults = [];
  let peak = 0,
    active = 0;
  const seen = (name) => hits.get(name) || [];
  async function send(i, command, ch) {
    if (!command.startsWith('test-fleet-')) {
      ch.write('Linux\nVEYOPS_OS=Linux\n');
      ch.exit(0);
      ch.end();
      return;
    }
    const log = seen(command);
    log.push(i);
    hits.set(command, log);
    if (command !== 'test-fleet-partial') {
      if (i !== 0 || held.has(command)) faults.push([command, i, 'unexpected dispatch']);
      held.set(command, ch);
      ch.write('accepted, awaiting result\n');
      return;
    }
    const first = i === 0 ? 0 : 1 + Math.floor((i - 1) / 20) * 20;
    if (finished.has(i) || finished.size < first)
      faults.push([i, 'duplicate or early', finished.size]);
    peak = Math.max(peak, ++active);
    await delay(120);
    ch.write('host ' + i + '\n');
    finished.add(i);
    active--;
    ch.exit(i === 3 ? 7 : 0);
    ch.end();
  }
  try {
    for (let i = 0; i < 100; i++) {
      const key = require('node:crypto').generateKeyPairSync('ec', {
        namedCurve: 'prime256v1',
        privateKeyEncoding: { type: 'sec1', format: 'pem' },
      }).privateKey;
      const username = 'operator' + i;
      const server = new Server({ hostKeys: [key] }, (client) => {
        sockets.add(client);
        client
          .on('error', () => {})
          .on('close', () => sockets.delete(client))
          .on('authentication', (auth) => {
            if (
              auth.method === 'password' &&
              auth.username === username &&
              auth.password === password
            )
              auth.accept();
            else auth.reject(['password']);
          })
          .on('ready', () =>
            client.on('session', (accept) =>
              accept()
                .on('pty', (ok) => ok())
                .on('exec', (open, _reject, { command }) => {
                  const ch = open();
                  ch.on('error', () => {});
                  send(i, command, ch).catch((e) => faults.push(e.message));
                }),
            ),
          );
      });
      server.listen(0, '127.0.0.1');
      await once(server, 'listening');
      peers.push({
        server,
        username,
        port: server.address().port,
        hostKeyFingerprint: createHash('sha256')
          .update(utils.parseKey(key).getPublicSSH())
          .digest('hex'),
      });
    }
    for (const key of ['port', 'hostKeyFingerprint'])
      assert.equal(new Set(peers.map((p) => p[key])).size, 100);
    await work({ peers, password, seen, held, finished, peak: () => peak });
    assert.deepEqual(faults, []);
  } finally {
    for (const s of sockets) s.end();
    await Promise.all(peers.map(({ server }) => new Promise((ok) => server.close(ok))));
  }
}

async function checkMixed(ctx, first) {
  await ctx.post('node-types', {
    id: 'station',
    name: '气象站',
    categoryId: 'iot',
    state: 'PUBLISHED',
  });
  const device = await ctx.post('nodes', { name: '温度计', typeId: 'station', typeVersion: 1 });
  const group = await ctx.post('node-groups', { name: '混合机房', nodeIds: [first, device.id] });
  const filtered = await ctx.get('nodes?typeId=server&groupId=' + group.id);
  assert.deepEqual(
    filtered.items.map((n) => n.id),
    [first],
  );
  const complete = await ctx.get('node-groups/' + group.id);
  assert.ok(!complete.canControl && complete.blockedReasons.includes('MIXED_TYPES'));
  await pageFor(ctx, async (page) => {
    await page.goto('/#/nodes?groupId=' + group.id + '&typeId=server');
    await page.getByText('当前显示 1 个 · 匹配 1 个 · 全组 2 个').waitFor();
    await page.getByText('混合组不能整组控制').waitFor();
    assert.equal(await page.getByRole('button', { name: '整组控制', exact: true }).count(), 0);
  });
  const err = await ctx.call(
    'POST',
    'node-actions/preview',
    action(group.id, 'test-fleet-blocked'),
    409,
  );
  assert.equal(err.details.reason, 'MIXED_TYPES');
  await ctx.call('POST', 'commands/preview', { groupIds: [group.id] }, 400);
  return group.id;
}

async function exercise({ driver, preset, host, sql, proof }) {
  proof.roles = ['ADMIN', 'OPERATOR', 'VIEWER'];
  await fleet(async (lab) => {
    const ids = [];
    let group, unknown, confirmation;
    const audit = async (id) => {
      const rows = await sql(
        'select id from audit_logs where resource_id=? and action=?',
        id,
        'node.action.execute',
      );
      assert.equal(rows.length, 1);
      return rows[0].id;
    };
    const run = async (user, name) => {
      const preview = await user.call(
        'POST',
        'node-actions/preview',
        action(group, 'test-fleet-' + name),
        200,
      );
      assert.deepEqual(
        preview.members.map((n) => n.id),
        ids,
      );
      assert.deepEqual(
        preview.batches.map((b) => b.size),
        sizes,
      );
      assert.equal(preview.batches[0].successPercent, 100);
      const request = { previewId: preview.previewId, confirmationId: randomUUID() };
      const { taskId } = await user.post('node-actions/execute', request);
      assert.equal((await user.post('node-actions/execute', request)).taskId, taskId);
      proof[name] = { taskId, previewId: preview.previewId, auditId: await audit(taskId) };
      return { taskId, request };
    };
    await host(
      {},
      async (admin, { enabled }) => {
        if (preset === 'operations')
          assert.ok(
            !enabled.some((m) => ['delivery', 'flows', 'projects', 'mqtt', 'wss'].includes(m)),
          );
        const operator = await member(admin, 'fieldops');
        const viewer = await member(admin, 'shiftreader', 'VIEWER');
        const credential = await admin.post('credentials', {
          name: '测试口令',
          type: 'SSH_PASSWORD',
          secret: { password: lab.password },
        });
        for (const { username, port, hostKeyFingerprint } of lab.peers) {
          const target = await admin.post('servers', {
            name: username,
            username,
            port,
            hostKeyFingerprint,
            host: '127.0.0.1',
            credentialId: credential.id,
          });
          ids.push(target.id);
        }
        proof.mixedGroup = await checkMixed(admin, ids[0]);
        group = (await admin.post('node-groups', { name: '分批巡检', nodeIds: ids })).id;
        proof.group = group;
        await viewer.call('POST', 'node-actions/preview', action(group, 'test-fleet-blocked'), 403);
        const partial = (await run(operator, 'partial')).taskId;
        const result = await taskFinished(admin, partial);
        assert.equal(result.status, 'PARTIAL_FAILED', result.errorSummary);
        assert.deepEqual(
          result.nodeBatches.map((b) => [b.size, b.successful, b.status]),
          sizes.map((n, i) => [n, i === 1 ? 19 : n, 'PASSED']),
        );
        assert.equal(lab.finished.size, 100);
        assert.equal(lab.seen('test-fleet-partial').length, 100);
        assert.ok(lab.peak() >= 2 && lab.peak() <= 4, 'peak ' + lab.peak());
        const targets = await admin.get('tasks/' + partial + '/targets');
        assert.deepEqual(
          targets.map((t) => t.serverId),
          ids,
        );
        assert.deepEqual(
          targets.filter((t) => t.canRetry).map((t) => t.serverId),
          [ids[3]],
        );
        Object.assign(proof.partial, { success: 99, failed: 1, peak: lab.peak(), batches: sizes });
        const revoked = (await run(operator, 'revoke')).taskId;
        const canary = await eventually(() => lab.held.get('test-fleet-revoke'));
        await admin.call('PATCH', 'users/' + operator.user.id, { role: 'VIEWER' });
        canary.exit(0);
        canary.end();
        const denied = await taskFinished(admin, revoked);
        assert.notEqual(denied.status, 'SUCCESS');
        assert.ok(denied.nodeBatches.slice(1).every((b) => b.status === 'CANCELLED'));
        assert.deepEqual(lab.seen('test-fleet-revoke'), [0]);
        proof.revoke.dispatches = 1;
        ({ taskId: unknown, request: confirmation } = await run(admin, 'interrupt'));
        await eventually(() => lab.held.has('test-fleet-interrupt'));
      },
      true,
    );
    if (driver === 'sqlite') await delay(46000);
    await host({}, async (admin) => {
      const result = await taskFinished(admin, unknown);
      assert.equal(result.status, 'NEEDS_ATTENTION');
      assert.equal(result.nodeBatches[0].status, 'PAUSED');
      assert.ok(result.nodeBatches.slice(1).every((b) => b.status === 'CANCELLED'));
      const targets = await admin.get('tasks/' + unknown + '/targets');
      assert.deepEqual(
        targets.map((t) => t.serverId),
        ids,
      );
      assert.equal(targets[0].status, 'NEEDS_ATTENTION');
      assert.ok(targets.every((t) => !t.canRetry));
      assert.equal((await admin.post('node-actions/execute', confirmation)).taskId, unknown);
      assert.equal(await audit(unknown), proof.interrupt.auditId);
      assert.deepEqual(lab.seen('test-fleet-interrupt'), [0]);
      assert.deepEqual(lab.seen('test-fleet-blocked'), []);
      proof.interrupt.status = result.status;
      proof.interrupt.dispatches = 1;
    });
  });
}
scenario('ssh', 'operations', exercise).catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
