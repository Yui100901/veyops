// Construct the historical project through the 90e8a404 HTTP API. The test
// runner supplies a disposable SSH HOME shared by the old and new readers.
const assert = require('node:assert/strict');
const { randomUUID } = require('node:crypto');
const { spawn } = require('node:child_process');
const { join } = require('node:path');
const { readFile, mkdir } = require('node:fs/promises');
const { withSSHServer } = require('../../node-management/fixtures.cjs');
const { powerRoom } = require('../../node-management/action-fixture.cjs');
const { graph, publish } = require('../flow-fixture.cjs');
const { eventually } = require('../fixture.cjs');
const { member } = require('../scenarios/fixture.cjs');

async function builder(workspace, work) {
  const home = join(workspace, 'builder');
  await mkdir(home, { mode: 0o700 });
  const children = new Set();
  const deliver = async () => readFile(join(home, 'deliveries'), 'utf8');
  try {
    await withSSHServer(
      '临时历史构建机',
      (ssh) => work({ ...ssh, deliver }),
      (command, channel) => {
        // The pinned, password-protected listener accepts the local test
        // installation only. Keep application secrets out of the subprocess.
        const child = spawn('bash', ['-c', command], {
          cwd: home,
          env: { HOME: home, PATH: process.env.PATH, LC_ALL: 'C' },
        });
        children.add(child);
        child.stdin.on('error', () => {});
        channel.pipe(child.stdin);
        child.stdout.pipe(channel, { end: false });
        child.stderr.pipe(channel.stderr, { end: false });
        child.on('close', (code) => {
          children.delete(child);
          if (!channel.destroyed) {
            channel.exit(code ?? 1);
            channel.end();
          }
        });
        return null;
      },
    );
  } finally {
    for (const child of children) child.kill();
  }
}

async function project(ctx, ssh, sql) {
  const { get, post, call } = ctx;
  const credential = await post('credentials', ssh.credentialInput);
  const server = await post('servers', {
    name: '历史构建机',
    host: '127.0.0.1',
    port: ssh.port,
    username: 'build',
    credentialId: credential.id,
    hostKeyFingerprint: ssh.fingerprint,
  });
  const p = await post('projects', { name: '升级前交付', slug: 'original' });
  const base = 'projects/' + p.id;
  const definition = await post(base + '/artifact-definitions', {
    name: '版本',
    kind: 'FILE',
    slug: 'site',
    relativePath: 'out/version',
  });
  const path = base + '/execution-graph';
  const draft = graph(
    [
      ['start', 'START', '受控交付', { start: { execution: { serverId: server.id } } }],
      [
        'write',
        'SHELL',
        '交付文件',
        {
          shell: {
            command:
              'set -e\nmkdir out\nprintf original > out/version\nprintf one >> "$HOME/deliveries"',
          },
        },
      ],
      [
        'end',
        'END',
        '登记产物',
        {
          finish: {
            workspaceRetention: 'ALWAYS_CLEAN',
            artifacts: [{ artifactDefinitionId: definition.id }],
          },
        },
      ],
    ],
    [
      ['start', 'write'],
      ['write', 'end'],
    ],
  );
  await publish(ctx, path, draft);
  const version = (await get(path)).publishedVersion;
  assert.ok(version);
  const env = await call('PUT', 'access/environments', {
    name: '正式环境',
    projectId: p.id,
    flowIds: ['start'],
    serverIds: [server.id],
  });
  const user = await member(ctx, 'review', 'OPERATOR');
  const scope = await member(ctx, 'scoped', 'OPERATOR', [p.id]);
  const access = 'users/' + scope.user.id + '/access';
  await call('PUT', access, {
    ...(await get(access)),
    serverIds: [server.id],
    commandServerIds: [server.id],
  });
  const grant = await get(access);
  assert.deepEqual(grant.commandServerIds, [server.id]);
  await call('PUT', 'access/environments/' + env.id + '/protection', {
    enabled: true,
    revision: '',
    environmentRevision: env.revision,
    approverIds: [user.user.id],
  });
  const body = { environmentId: env.id, flowId: 'start', version, serverId: server.id, inputs: {} };
  const plan = await call('POST', 'access/preview', body, 200);
  assert.ok(plan.protected);
  const request = await post('access/approvals', {
    ...body,
    reason: '存量交付复核',
    expectedConfigurationHash: plan.configurationHash,
    idempotencyKey: randomUUID(),
  });
  const decision = 'access/approvals/' + request.id;
  await call('POST', decision + '/decision', { decision: 'APPROVE' }, 403);
  await user.call('POST', decision + '/decision', { decision: 'APPROVE' }, 200);
  const { runId } = await post(decision + '/execute', {});
  const run = await eventually(async () => {
    const current = await get(path + '/runs/' + runId);
    return ['SUCCESS', 'FAILED', 'CANCELLED'].includes(current.status) && current;
  }, 45000);
  assert.equal(
    run.status,
    'SUCCESS',
    run.nodes.map((n) => n.status + ' ' + (n.errorSummary || '')).join(', '),
  );
  assert.equal(await ssh.deliver(), 'one');
  const [artifact] = await sql(
    'select id from artifacts where graph_run_id=? and artifact_definition_id=?',
    runId,
    definition.id,
  );
  assert.ok(artifact?.id);
  return {
    projectId: p.id,
    serverId: server.id,
    credentialId: credential.id,
    definition: definition.id,
    path,
    version,
    access,
    grant,
    runId,
    approvalId: request.id,
    artifactId: artifact.id,
  };
}

async function populate(ctx, peer, ssh, sql) {
  const release = await project(ctx, ssh, sql);
  const { post, call } = ctx;
  const room = await powerRoom(ctx, peer);
  const { a, b, s } = room;
  const mixed = await post('node-groups', {
    name: '原有混合组',
    nodeIds: [s.id, release.serverId, a.id],
  });
  const action = {
    target: { groupId: room.rack.id },
    capability: { key: 'power.set', version: 1 },
    parameters: { on: true },
  };
  const preview = await call('POST', 'node-actions/preview', action, 200);
  const confirmation = { previewId: preview.previewId, confirmationId: randomUUID() };
  const { taskId } = await post('node-actions/execute', confirmation);
  await room.waitTask(taskId, (t) => t.nodeTargets.every((v) => v.status === 'ACCEPTED'));
  assert.equal(peer.actions.length, 2);
  for (const op of peer.actions) await room.receipt(op, 'SUCCESS');
  const task = await room.waitTask(taskId, (t) => t.status === 'SUCCESS');
  assert.deepEqual(
    task.nodeTargets.map((v) => v.nodeId),
    [a.id, b.id],
  );
  const ops = task.nodeTargets.map((v) => v.operationId);
  return { release, room, mixed, action, taskId, confirmation, ops };
}
module.exports = { builder, populate };
