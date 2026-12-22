const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { randomBytes, randomUUID: uuid } = require('node:crypto');
const { once } = require('node:events');
const { mkdtemp, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

const json = JSON.stringify;
const marker = 'private-fixture-' + uuid();

// The same canvas and login cookies are used against both servers. Give each
// writer a fresh project so their revisions and version histories can be
// compared without deleting or resetting data between runs.
function controlGraph(serverId, message = 'first') {
  return {
    model: 'FLOW_V2',
    nodes: [
      { id: 'entry', name: '控制流', type: 'START', start: { execution: { serverId } } },
      { id: 'note', name: '记录', type: 'LOG', message },
      { id: 'wait', name: '等待', type: 'DELAY', delaySeconds: 2 },
      { id: 'finish', name: '结束', type: 'END' },
    ],
    edges: [
      { from: 'entry', to: 'note' },
      { from: 'note', to: 'wait' },
      { from: 'wait', to: 'finish' },
    ],
    endpoints: [{ startId: 'entry', endId: 'finish' }],
    templates: [],
  };
}

async function check(binary) {
  require('@nestjs/common').Logger.overrideLogger(false);
  const { createApp } = require('../../apps/api/dist/bootstrap');
  const {
    initialGraphDraft,
  } = require('../../apps/api/dist/core/database/execution-graphs-migration');
  const app = await createApp();
  let origin, cookie, viewer, serverId, template, goProject, reference, expected;
  const missing = uuid();
  const legacy = JSON.parse(initialGraphDraft);

  async function request(
    path,
    body,
    status = body ? 201 : 200,
    session = cookie,
    method = body ? 'POST' : 'GET',
  ) {
    const response = await fetch(origin + '/api/v1' + path, {
      method,
      headers: { cookie: session ?? '', origin, 'content-type': 'application/json' },
      body: json(body),
      signal: AbortSignal.timeout(10000),
    });
    const text = await response.text();
    assert.ok(!text.includes(marker), 'Private value leaked in ' + path);
    const result = JSON.parse(text);
    assert.equal(
      response.status,
      status,
      method + ' ' + path + ' returned ' + response.status + ' ' + json(result.error),
    );
    if (path === '/auth/login') return response.headers.getSetCookie()[0].split(';')[0];
    return result.data ?? result.error;
  }

  async function exercise(project) {
    const base = '/projects/' + project + '/execution-graph';
    const post = (path, body, status, session) => request(base + path, body, status, session);
    const read = () => request(base);
    const save = (expectedRevision, definition, status = 200, session) =>
      request(base + '/draft', { expectedRevision, definition }, status, session, 'PUT');
    const { revision, draft } = await read();
    const incomplete = await post('/validate', { definition: draft });
    assert.ok(incomplete.issues.length > 0, 'Unconfigured starter template passed validation');
    const canvas = controlGraph(serverId);
    const definition = { canvas, flows: [{ id: 'forged' }] };
    const body = { definition };
    const rev = { expectedRevision: revision };
    await post('/_draft-fields', body, 401, '');
    for (const [suffix, payload] of [
      ['/_draft-fields', body],
      ['/validate', body],
      ['/_publication-fields', rev],
      ['/publication-impact', rev],
      ['/publish', rev],
      ['/versions/1/_restore-fields', rev],
      ['/versions/1/restore', rev],
    ])
      await post(suffix, payload, 403, viewer);
    await save(revision, definition, 403, viewer);

    // Legacy input produces a diagnostic and cannot replace the editable canvas.
    await save(revision, legacy, 400);
    const old = await post('/validate', { definition: legacy });
    assert.match(old.issues[0].message, /FLOW_V2/);
    const secret = { canvas: controlGraph(serverId, 'api_key=' + marker) };
    const extra = structuredClone(canvas);
    extra.nodes[0].start.execution.unknown = marker;
    for (const invalid of [secret, { canvas: extra }]) {
      await post('/_draft-fields', { definition: invalid }, 400);
      await save(revision, invalid, 400);
    }
    const cycle = structuredClone(canvas);
    cycle.edges.push({ from: 'finish', to: 'entry' });
    await save(revision, { canvas: cycle }, 400);
    assert.equal((await read()).revision, revision);

    const fields = await post('/_draft-fields', body);
    assert.ok(fields.nodes.every((node) => node.referenceName));
    const expanded = await post('/_draft-fields', { definition: { canvas: template } });
    assert.equal(expanded.endpoints.length, 3);
    const blocked = await post('/validate', { definition: secret });
    assert.ok(blocked.issues.length > 0, 'A private value passed validation');
    const validation = await post('/validate', body);
    assert.deepEqual(validation.issues, []);
    const unavailable = { canvas: controlGraph(missing) };
    const diagnostic = await post('/validate', { definition: unavailable });
    assert.equal(diagnostic.issues[0].fieldId, 'start.execution.serverId');
    const invalid = await save(revision, unavailable);
    const rejected = { expectedRevision: invalid.revision };
    await post('/_publication-fields', rejected, 400);
    await post('/publish', rejected, 400);
    assert.equal((await read()).publishedVersion, null);

    const first = await save(invalid.revision, definition);
    assert.equal(first.revision, revision + 2);
    assert.deepEqual(first.draft.canvas, fields);
    assert.deepEqual(
      first.draft.flows.map((flow) => flow.id),
      ['entry'],
    );
    await save(invalid.revision, definition, 409);
    for (const suffix of ['/publish', '/_publication-fields', '/publication-impact']) {
      const stale = await post(suffix, rejected, 409);
      assert.equal(stale.details.currentRevision, first.revision);
    }
    const ready = { expectedRevision: first.revision };
    const candidate = await post('/_publication-fields', ready);
    const added = await post('/publication-impact', ready);
    assert.equal(added.flows[0].change, 'ADDED');
    const v1 = await post('/publish', ready);
    assert.equal(v1.publishedVersion, 1);
    assert.deepEqual(await post('/publish', ready), v1);
    assert.deepEqual((await post('/publication-impact', ready)).flows, []);
    const second = await save(first.revision, { canvas: controlGraph(serverId, 'second') });
    const current = { expectedRevision: second.revision };
    const changed = await post('/publication-impact', current);
    assert.equal(changed.flows[0].change, 'CHANGED');
    assert.equal((await post('/publish', current)).publishedVersion, 2);
    await post('/versions/999/_restore-fields', current, 404);
    const previous = await post('/versions/1/_restore-fields', current);
    assert.deepEqual(previous, candidate);
    const restored = await post('/versions/1/restore', current);
    assert.equal(restored.revision, second.revision + 1);
    assert.equal(restored.publishedVersion, 2);
    assert.deepEqual(restored.draft, first.draft);
    await post('/versions/1/restore', current, 409);
    assert.deepEqual((await read()).draft, first.draft);
    const frozen = (await request(base + '/versions/2')).definition;
    assert.deepEqual(frozen.canvas, second.draft.canvas);

    const plan = { name: 'Standalone canvas', canvas };
    const compile = '/operation-plans/_compile';
    await request(compile, plan, 403, viewer);
    await request(compile, { ...plan, entryStartId: 'missing' }, 400);
    await request(compile, { ...plan, canvas: cycle }, 400);
    const projectOnly = structuredClone(canvas);
    projectOnly.nodes[0].start.release = { serviceId: missing };
    await request(compile, { ...plan, canvas: projectOnly }, 400);
    const entry = await request(compile, plan);
    assert.deepEqual(entry, { entryStartId: 'entry' });
    const stored = await request('/operation-plans', plan);
    assert.equal(stored.sharedExecution, true);
    assert.equal(stored.entryStartId, entry.entryStartId);
    assert.deepEqual(stored.canvas, canvas);
    return { fields, expanded, candidate, added, changed, restored: restored.draft, frozen, entry };
  }

  try {
    await app.listen(0, '127.0.0.1');
    origin = await app.getUrl();
    cookie = await request('/auth/login', {
      username: 'root',
      password: process.env.ADMIN_PASSWORD,
    });
    await request('/auth/dismiss-password-reminder', {}, 200);
    const username = 'authoring-viewer',
      password = uuid(),
      next = uuid();
    await request('/users', { username, role: 'VIEWER', password });
    const session = await request('/auth/login', { username, password }, 201, '');
    await request(
      '/auth/change-password',
      { currentPassword: password, newPassword: next },
      200,
      session,
    );
    viewer = await request('/auth/login', { username, password: next }, 201, '');

    // Field and resource checks need an active credential and a trusted host
    // fingerprint. Neither the graph nor the plan is submitted for execution.
    const credential = await request('/credentials', {
      name: 'Test SSH',
      type: 'SSH_PASSWORD',
      secret: { password: uuid() },
    });
    serverId = (
      await request('/servers', {
        name: 'Fixture',
        host: '192.0.2.1',
        username: 'fixture',
        credentialId: credential.id,
        hostKeyFingerprint: 'a'.repeat(64),
      })
    ).id;
    const project = async (slug) => (await request('/projects', { name: slug, slug })).id;
    reference = await project('ts-authoring');
    goProject = await project('go-authoring');
    template = (
      await request('/projects/' + reference + '/execution-graph/draft/templates/expand', {
        templateId: 'COMPLETE_CI_CD',
      })
    ).canvas;
    expected = await exercise(reference);
  } finally {
    await app.close();
  }
  // Stop the legacy owner before migrating its database and reusing the session.
  execFileSync(binary, ['migrate'], { stdio: 'inherit' });
  const go = spawn(binary, ['serve', '--standalone'], {
    env: {
      ...process.env,
      HOST: '127.0.0.1',
      PORT: new URL(origin).port,
      TASK_EXECUTOR: 'go',
      WORKER_ENABLED: 'true',
      VEYOPS_AI_AGENT_ENABLED: 'false',
      TS_UPSTREAM: 'invalid-upstream',
    },
    stdio: 'inherit',
  });
  const exited = once(go, 'exit');
  try {
    const deadline = Date.now() + 10000;
    for (;;) {
      assert.equal(go.exitCode, null, 'Go standalone exited before readiness');
      const ready = await fetch(origin + '/readyz/worker', {
        signal: AbortSignal.timeout(1000),
      }).catch(() => null);
      if (ready?.ok && (await ready.json()).ready) break;
      assert.ok(Date.now() < deadline, 'Go worker did not become ready');
      await delay(50);
    }
    assert.deepEqual(await exercise(goProject), expected);

    // Read a Nest-authored version and restore it using the new writer.
    const graph = '/projects/' + reference + '/execution-graph';
    const migrated = await request(graph);
    assert.deepEqual(migrated.draft, expected.restored);
    const restored = await request(graph + '/versions/2/restore', {
      expectedRevision: migrated.revision,
    });
    assert.deepEqual(restored.draft, expected.frozen);
    assert.equal(restored.revision, migrated.revision + 1);
    assert.equal(restored.publishedVersion, 2);
    console.log(
      process.env.DATABASE_CLIENT,
      'graph drafts, publication, restore and canvas plans match Nest with standalone Go',
    );
  } finally {
    const timeout = setTimeout(() => go.kill('SIGKILL'), 10000);
    try {
      go.kill();
      const [code, signal] = await exited;
      assert.ok(
        code === 0 || (process.platform === 'win32' && signal === 'SIGTERM'),
        'Unexpected exit: ' + (signal ?? code),
      );
    } finally {
      clearTimeout(timeout);
    }
  }
}

async function main(driver) {
  const binary = process.env.VEYOPS_BINARY;
  assert.ok(binary, 'Set VEYOPS_BINARY');
  assert.ok(driver === 'sqlite' || driver === 'postgres', 'Pass sqlite or postgres');
  const dir = await mkdtemp(join(tmpdir(), 'veyops-authoring-'));
  try {
    Object.assign(process.env, {
      NODE_ENV: 'production',
      DATA_DIR: dir,
      DATABASE_PATH: join(dir, 'app.db'),
      DATABASE_CLIENT: driver,
      DATABASE_MIGRATION_OWNER: 'kysely',
      DATABASE_URL: '',
      ADMIN_PASSWORD: uuid(),
      ENCRYPTION_KEY: randomBytes(32).toString('hex'),
      WORKER_ENABLED: 'false',
      COOKIE_SECURE: 'false',
    });
    if (driver === 'sqlite') return await check(binary);
    const { withIsolatedPostgres } = require('../../apps/api/dist/tests/helpers/isolated-postgres');
    assert.ok(process.env.VEYOPS_TEST_POSTGRES_URL, 'Set VEYOPS_TEST_POSTGRES_URL');
    await withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL, async (url) => {
      process.env.DATABASE_URL = url;
      await check(binary);
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

main(process.argv[2]).catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
