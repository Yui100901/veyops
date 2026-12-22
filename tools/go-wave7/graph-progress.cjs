const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { randomBytes, randomUUID: uuid } = require('node:crypto');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const { withHost } = require('./host.cjs');

const binary = process.env.VEYOPS_BINARY;
const driver = process.argv[2];
assert.ok(
  binary && ['sqlite', 'postgres'].includes(driver),
  'Set VEYOPS_BINARY and pass sqlite or postgres',
);

// Exercise the entire write path through the standalone API. The registered
// target is an offline fixture. Neither branch has a remote operation.
function example(serverId, seconds) {
  return {
    canvas: {
      model: 'FLOW_V2',
      templates: [],
      nodes: [
        { id: 'start', name: 'Start', type: 'START', start: { execution: { serverId } } },
        { id: 'pick', name: 'Pick', type: 'CONDITION', condition: { value: 'pause' } },
        { id: 'wait', name: 'Wait', type: 'DELAY', delaySeconds: seconds },
        { id: 'note', name: 'Message', type: 'LOG', message: 'ready' },
        { id: 'end', name: 'Finish', type: 'END' },
      ],
      edges: [
        { from: 'start', to: 'pick' },
        { from: 'pick', to: 'wait', when: 'TRUE' },
        { from: 'pick', to: 'note', when: 'FALSE' },
        { from: 'wait', to: 'end' },
        { from: 'note', to: 'end' },
      ],
      endpoints: [{ startId: 'start', endId: 'end' }],
    },
  };
}

// Simulate an upgrade with historical manual gates still waiting for an
// administrator. The public editor no longer creates this legacy flow type.
async function seedGates(project, actor) {
  const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
  const db = new DatabaseService();
  try {
    // Offline fixture only. Use the query builder without starting the legacy migrator.
    return await db.db.transaction().execute(async (tx) => {
      const { id: graph } = await tx
        .selectFrom('execution_graphs')
        .select('id')
        .where('project_id', '=', project)
        .executeTakeFirstOrThrow();
      const at = Date.now();
      const flow = {
        id: 'legacy',
        name: 'Legacy approval',
        nodes: [
          { id: 'start', name: 'Start', type: 'START' },
          { id: 'gate', name: 'Approve', type: 'APPROVAL', approval: { timeoutSeconds: 600 } },
          { id: 'end', name: 'Done', type: 'END' },
        ],
        edges: [
          { from: 'start', to: 'gate' },
          { from: 'gate', to: 'end' },
        ],
      };
      await tx
        .insertInto('execution_graph_versions')
        .values({
          id: uuid(),
          graph_id: graph,
          version: 1,
          source_revision: 1,
          definition_json: JSON.stringify({ flows: [flow] }),
          created_at: at,
          created_by: actor,
        })
        .execute();
      await tx
        .updateTable('execution_graphs')
        .set({ published_version: 1 })
        .where('id', '=', graph)
        .execute();
      const ids = [uuid(), uuid()];
      for (const id of ids) {
        await tx
          .insertInto('execution_flow_runs')
          .values({
            id,
            project_id: project,
            graph_id: graph,
            version: 1,
            flow_id: flow.id,
            flow_name: flow.name,
            created_by: actor,
            idempotency_key: uuid(),
            request_hash: 'a'.repeat(64),
            configuration_hash: 'b'.repeat(64),
            inputs_json: '{"inputs":{}}',
            status: 'WAITING',
            created_at: at,
          })
          .execute();
        await tx
          .insertInto('execution_node_runs')
          .values(
            flow.nodes.map((n, i) => ({
              id: uuid(),
              run_id: id,
              node_id: n.id,
              name: n.name,
              node_type: n.type,
              position: i,
              log: '',
              started_at: i === 2 ? null : at,
              finished_at: i === 0 ? at : null,
              status: ['SUCCESS', 'WAITING', 'PENDING'][i],
              output_json: i === 1 ? JSON.stringify({ expiresAt: at + 600000 }) : null,
            })),
          )
          .execute();
      }
      return ids;
    });
  } finally {
    await db.onApplicationShutdown();
  }
}

async function exercise(url = '') {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-graph-progress-'));
  const password = uuid();
  Object.assign(process.env, {
    NODE_ENV: 'production',
    DATABASE_CLIENT: driver,
    DATABASE_URL: url,
    DATABASE_PATH: join(dir, 'state.db'),
    DATA_DIR: dir,
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'true',
    TASK_EXECUTOR: 'go',
    VEYOPS_AI_AGENT_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  });
  let cookie, origin, graph, flow, actor, legacyProject, operator;
  async function send(
    path,
    body,
    status = body ? 201 : 200,
    session = cookie,
    method = body ? 'POST' : 'GET',
  ) {
    const response = await fetch(origin + '/api/v1' + path, {
      method,
      headers: { origin, cookie: session || '', 'content-type': 'application/json' },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(8000),
    });
    const payload = await response.json();
    assert.equal(
      response.status,
      status,
      method + ' ' + path + ' returned ' + response.status + ' ' + JSON.stringify(payload.error),
    );
    if (path === '/auth/login') return response.headers.getSetCookie()[0].split(';')[0];
    return payload.data;
  }
  async function host(work) {
    await withHost(binary, ['serve', '--standalone'], process.env, async (base) => {
      origin = base;
      const deadline = Date.now() + 10000;
      while (!(await fetch(origin + '/readyz/worker', { signal: AbortSignal.timeout(2000) })).ok) {
        assert.ok(Date.now() < deadline, 'Waiting for the standalone worker');
        await delay(50);
      }
      await work();
    });
  }
  const node = (run, key) => run.nodes.find((n) => n.nodeId === key);
  const read = (id) => send(graph + '/runs/' + id);
  async function awaitRun(id, state) {
    const end = Date.now() + 15000;
    for (;;) {
      const run = await read(id);
      if (run.status === state) return run;
      assert.ok(Date.now() < end, 'Run stuck at ' + run.status + ' instead of ' + state);
      await delay(100);
    }
  }
  async function publish(definition) {
    const { revision } = await send(graph);
    const draft = await send(
      graph + '/draft',
      { definition, expectedRevision: revision },
      200,
      cookie,
      'PUT',
    );
    assert.deepEqual((await send(graph + '/validate', { definition })).issues, []);
    const changed = await send(graph + '/publish', { expectedRevision: draft.revision });
    return changed.publishedVersion;
  }
  async function submission(version, value) {
    const args = { version, inputs: { value } };
    const plan = await send(flow + '/preview', args);
    assert.match(plan.configurationHash, /^[a-f0-9]{64}$/);
    return { ...args, expectedConfigurationHash: plan.configurationHash, idempotencyKey: uuid() };
  }
  try {
    execFileSync(binary, ['migrate'], { stdio: 'inherit' });
    let running, original;
    await host(async () => {
      cookie = await send('/auth/login', { username: 'root', password });
      await send('/auth/dismiss-password-reminder', {}, 200);
      actor = (await send('/auth/me')).id;
      const opPassword = uuid(),
        changed = uuid();
      await send('/users', { username: 'operator', role: 'OPERATOR', password: opPassword });
      const first = await send(
        '/auth/login',
        { username: 'operator', password: opPassword },
        201,
        '',
      );
      await send(
        '/auth/change-password',
        { currentPassword: opPassword, newPassword: changed },
        200,
        first,
      );
      operator = await send('/auth/login', { username: 'operator', password: changed }, 201, '');
      const cred = await send('/credentials', {
        name: 'Control test',
        type: 'SSH_PASSWORD',
        secret: { password: uuid() },
      });
      const server = await send('/servers', {
        name: 'Offline fixture',
        host: '192.0.2.1',
        username: 'fixture',
        credentialId: cred.id,
        hostKeyFingerprint: 'a'.repeat(64),
      });
      const project = await send('/projects', { name: 'Control flow', slug: 'control-flow' });
      legacyProject = (await send('/projects', { name: 'Historical gates', slug: 'legacy-gates' }))
        .id;
      graph = '/projects/' + project.id + '/execution-graph';
      flow = graph + '/flows/start';
      const v = await publish(example(server.id, 4));
      const immediate = await submission(v, 'go');
      await send(flow + '/run', { ...immediate, expectedConfigurationHash: '0'.repeat(64) }, 409);
      const [one, two] = await Promise.all([
        send(flow + '/run', immediate),
        send(flow + '/run', immediate),
      ]);
      assert.equal(one.id, two.id);
      const done = await awaitRun(one.id, 'SUCCESS');
      assert.equal(node(done, 'wait').status, 'SKIPPED');
      assert.equal(node(done, 'note').status, 'SUCCESS');
      await send(flow + '/run', { ...immediate, inputs: { value: 'pause' } }, 409);
      const long = await submission(v, 'pause');
      const cancel = await send(flow + '/run', long);
      await awaitRun(cancel.id, 'WAITING');
      const cancelURL = graph + '/runs/' + cancel.id + '/cancel';
      assert.equal((await send(cancelURL, {}, 201, operator)).status, 'CANCELLED');
      assert.equal((await send(cancelURL, {})).status, 'CANCELLED');
      original = await submission(v, 'pause');
      running = await send(flow + '/run', original);
      const waiting = await awaitRun(running.id, 'WAITING');
      assert.equal(node(waiting, 'note').status, 'SKIPPED');
      assert.equal(node(waiting, 'wait').status, 'WAITING');
      assert.equal(await publish(example(server.id, 300)), v + 1);
      await send(graph + '/versions/' + v + '/retire', {});
      assert.equal((await read(running.id)).status, 'WAITING');
    });
    const [accept, reject] = await seedGates(legacyProject, actor);
    await host(async () => {
      const target = '/projects/' + legacyProject + '/execution-graph/runs/';
      const gate = (id) => target + id + '/nodes/gate/decision';
      const approval = { decision: 'APPROVE' };
      await send(gate(accept), approval, 403, operator);
      await send(gate(accept), { decision: 'anything' }, 400);
      assert.equal((await send(gate(accept), approval)).status, 'SUCCESS');
      await send(gate(accept), approval, 409);
      assert.equal((await send(gate(reject), { decision: 'REJECT' })).status, 'FAILED');
      const done = await awaitRun(running.id, 'SUCCESS');
      assert.equal(done.version, original.version);
      assert.equal(node(done, 'wait').status, 'SUCCESS');
      assert.equal(node(done, 'end').status, 'SUCCESS');
      assert.equal((await send(flow + '/run', original)).id, running.id);
      await send(flow + '/run', { ...original, idempotencyKey: uuid() }, 409);
      const all = await send(graph + '/runs');
      assert.equal(all.filter((r) => r.id === running.id).length, 1);
    });
    console.log(
      driver,
      'standalone graph start, branches, duplicate submission, cancellation, approval and pinned restart passed',
    );
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}
async function main() {
  if (driver === 'sqlite') return exercise();
  const { withIsolatedPostgres } = require('../../apps/api/dist/tests/helpers/isolated-postgres');
  assert.ok(process.env.VEYOPS_TEST_POSTGRES_URL);
  await withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL, exercise);
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
