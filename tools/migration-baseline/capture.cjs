require('reflect-metadata');
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
const { createHash, createHmac } = require('node:crypto');
const { Logger } = require('@nestjs/common');
const { createApp } = require('../../apps/api/dist/bootstrap');
const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
const {
  CredentialsService,
} = require('../../apps/api/dist/modules/credentials/credentials.service');
const [stage, out] = process.argv.slice(2);
const dir = process.env.DATA_DIR;
const id = (i) => '10000000-0000-4000-8000-' + String(i).padStart(12, '0');
const signingSecret = 'phase-zero-synthetic-webhook-fixture-key';
const log = '历史任务完成\n';
const logKey = 'logs/2026/12/baseline.log';
const archiveKey = 'artifacts/fixture.txt';
const archive = 'synthetic workspace artifact\n';
const hash = (data) => createHash('sha256').update(data).digest('hex');
const save = (file, value) =>
  fs.writeFile(path.join(out, file), JSON.stringify(value, null, 2) + '\n');

async function seed(db, app, request) {
  const user = (await request('/auth/me')).data;
  await request('/auth/dismiss-password-reminder', {});
  const project = (await request('/projects', { name: 'Phase Zero Project', slug: 'phase-zero' }))
    .data;
  const now = 1700000000000;
  const both = { created_at: now, updated_at: now };
  const secret = await app
    .get(CredentialsService)
    .create(
      { name: 'Baseline SSH', type: 'SSH_PASSWORD', secret: { password: 'synthetic-only' } },
      user.id,
    );
  await db
    .insertInto('servers')
    .values({
      ...both,
      id: id(1),
      name: 'Fixture host',
      host: '127.0.0.1',
      port: 22,
      username: 'fixture',
      credential_id: secret.id,
    })
    .execute();
  await db
    .insertInto('services')
    .values({
      ...both,
      id: id(2),
      project_id: project.id,
      name: 'Baseline service',
      slug: 'baseline',
    })
    .execute();
  await db
    .insertInto('tasks')
    .values({
      ...both,
      id: id(3),
      task_type: 'COMMAND',
      name: 'Baseline historical task',
      status: 'SUCCESS',
      created_by: user.id,
      payload_json: '{}',
      log_file_key: logKey,
      started_at: now + 10,
      finished_at: now + 20,
    })
    .execute();
  await db
    .insertInto('artifacts')
    .values({
      id: id(4),
      project_id: project.id,
      service_id: id(2),
      artifact_type: 'FILE',
      storage_type: 'LOCAL_FILE',
      storage_key: archiveKey,
      archive_key: archiveKey,
      created_at: now,
      checksum: hash(archive),
      size_bytes: Buffer.byteLength(archive),
    })
    .execute();
  const graph = await db
    .selectFrom('execution_graphs')
    .selectAll()
    .where('project_id', '=', project.id)
    .executeTakeFirstOrThrow();
  await db
    .insertInto('execution_graph_versions')
    .values({
      id: id(5),
      graph_id: graph.id,
      version: 1,
      source_revision: 1,
      definition_json: graph.draft_json,
      created_by: user.id,
      created_at: now,
    })
    .execute();
  const draft = JSON.parse(graph.draft_json);
  draft.canvas.nodes.find((n) => n.type === 'START').name = 'Draft only';
  await db
    .updateTable('execution_graphs')
    .set({ revision: 2, published_version: 1, draft_json: JSON.stringify(draft) })
    .where('id', '=', graph.id)
    .execute();
  const signatureCredential = await app
    .get(CredentialsService)
    .create(
      { name: 'Baseline signature', type: 'CUSTOM_SECRET', secret: { value: signingSecret } },
      user.id,
    );
  const { nonce } = await db
    .selectFrom('credentials')
    .select('nonce')
    .where('id', '=', signatureCredential.id)
    .executeTakeFirstOrThrow();
  await db
    .insertInto('execution_graph_triggers')
    .values({
      ...both,
      id: id(6),
      project_id: project.id,
      flow_id: draft.flows[0].id,
      version: 1,
      name: 'Synthetic signed test',
      kind: 'WEBHOOK',
      enabled: 0,
      created_by: user.id,
      config_json: JSON.stringify({
        revision: id(7),
        credentialId: signatureCredential.id,
        credentialNonce: nonce,
        webhookProtocol: 'SIGNED',
      }),
    })
    .execute();
  for (const [key, content] of [
    [logKey, log],
    [archiveKey, archive],
  ]) {
    const file = path.join(dir, key);
    await fs.mkdir(path.dirname(file), { recursive: true });
    await fs.writeFile(file, content);
  }
  // A genuine viewer session is used to capture role denial after initial password change.
  await request('/users', {
    username: 'baseline-reader',
    role: 'VIEWER',
    password: 'initial-test-reader-password',
  });
  await save('fixture.json', { project: project.id, credential: secret.id });
}

async function readEvent(url, cookie, cursor) {
  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 5000);
  try {
    const res = await fetch(url, {
      headers: { cookie, ...(cursor && { 'last-event-id': cursor }) },
      signal: controller.signal,
    });
    assert.equal(res.status, 200);
    assert.match(res.headers.get('content-type'), /text\/event-stream/);
    let buffer = '';
    const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
    while (true) {
      const { value, done } = await reader.read();
      assert.ok(!done, 'no SSE event');
      buffer += value.replaceAll('\r', '');
      const frame = buffer
        .split('\n\n')
        .find((f) => f.includes('data: ') && buffer.includes(f + '\n\n'));
      if (frame)
        return {
          id: frame.match(/^id: (.+)$/m)[1],
          data: JSON.parse(frame.match(/^data: (.+)$/m)[1]),
        };
    }
  } finally {
    clearTimeout(timeout);
    controller.abort();
  }
}

async function main() {
  Logger.overrideLogger(false);
  const app = await createApp();
  try {
    await app.listen(0, '127.0.0.1');
    const origin = await app.getUrl(),
      api = origin + '/api/v1';
    async function login(username, password) {
      const r = await fetch(api + '/auth/login', {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ username, password }),
      });
      assert.equal(r.status, 201);
      return r.headers.getSetCookie()[0].split(';')[0];
    }
    const cookie = await login('root', process.env.ADMIN_PASSWORD);
    async function request(route, data, options = {}) {
      const {
        actor = cookie,
        method = data === undefined ? 'GET' : 'POST',
        status,
        raw,
        extra = {},
      } = options;
      const r = await fetch(api + route, {
        method,
        headers: { cookie: actor, 'content-type': 'application/json', ...extra },
        body: raw ?? JSON.stringify(data),
      });
      const body = await r.json();
      if (status) assert.equal(r.status, status, method + ' ' + route + ' ' + JSON.stringify(body));
      else assert.ok(r.ok, method + ' ' + route + ' ' + JSON.stringify(body));
      return body;
    }
    const db = app.get(DatabaseService).db;
    if (stage === 'seed') {
      await seed(db, app, request);
      const inventory = require('./inventory.cjs')(app);
      await fs.writeFile(path.join(out, 'inventory.tsv'), inventory);
      return;
    }
    const { project, credential } = JSON.parse(
      await fs.readFile(path.join(out, 'fixture.json'), 'utf8'),
    );
    const graphPath = '/projects/' + project + '/execution-graph';
    const task = (await request('/tasks/' + id(3))).data;
    const artifact = (await request('/artifacts/' + id(4))).data;
    const usage = (await request('/credentials/' + credential + '/usage')).data;
    const graph = (await request(graphPath)).data;
    const published = (await request(graphPath + '/versions/1')).data;
    assert.equal(task.status, 'SUCCESS');
    assert.equal(artifact.artifactId, id(4));
    assert.ok(artifact.instances.some((i) => i.id === id(4)));
    assert.equal(usage.total, 1);
    assert.ok(JSON.stringify(usage.items).includes(id(1)));
    assert.equal(graph.revision, 2);
    assert.equal(graph.publishedVersion, 1);
    const startName = (d) => d.canvas.nodes.find((n) => n.type === 'START').name;
    assert.equal(startName(graph.draft), 'Draft only');
    assert.notEqual(startName(published.definition), 'Draft only');
    const archiveDigest = hash(await fs.readFile(path.join(dir, archiveKey)));
    assert.equal(archiveDigest, hash(archive));
    const eventsUrl = api + '/tasks/' + id(3) + '/logs/stream';
    const first = await readEvent(eventsUrl, cookie);
    const resume = await readEvent(eventsUrl, cookie, first.id);
    assert.equal(first.data.content, log);
    assert.equal(resume.data.content, '');
    assert.equal(resume.data.complete, true);
    const viewer = await login('baseline-reader', 'initial-test-reader-password');
    await request(
      '/auth/change-password',
      {
        currentPassword: 'initial-test-reader-password',
        newPassword: 'updated-test-reader-password',
      },
      { actor: viewer, status: 200 },
    );
    const reader = await login('baseline-reader', 'updated-test-reader-password');
    const errors = {
      anonymous: await request('/tasks', undefined, { actor: '', status: 401 }),
      forbidden: await request('/backups', undefined, { actor: reader, status: 403 }),
      invalid: await request('/tasks/' + id(3) + '/logs?offset=-1', undefined, { status: 400 }),
      conflict: await request(
        graphPath + '/draft',
        { expectedRevision: 1, definition: graph.draft },
        { method: 'PUT', status: 409 },
      ),
    };
    const raw = '{ "inputValue" : "phase zero" }';
    const event = 'phase-zero',
      timestamp = String(Math.floor(Date.now() / 1000));
    const signature =
      'sha256=' +
      createHmac('sha256', signingSecret)
        .update(timestamp + '.' + event + '.' + raw)
        .digest('hex');
    const headers = {
      'x-veyops-timestamp': timestamp,
      'x-veyops-delivery': event,
      'x-veyops-signature': signature,
    };
    const webhookRoute = '/graph-webhooks/' + id(6) + '/test';
    const sent = await request(webhookRoute, undefined, {
      actor: '',
      method: 'POST',
      raw,
      extra: headers,
      status: 202,
    });
    const replayed = await request(webhookRoute, undefined, {
      actor: '',
      method: 'POST',
      raw,
      extra: headers,
      status: 202,
    });
    assert.equal(sent.data.id, replayed.data.id);
    assert.equal(sent.data.status, 'TESTED');
    errors.changedWebhookBytes = await request(webhookRoute, undefined, {
      actor: '',
      method: 'POST',
      raw: JSON.stringify(JSON.parse(raw)),
      extra: headers,
      status: 401,
    });
    await save(stage + '.json', {
      webhook: {
        raw,
        status: sent.data.status,
        replaySameEvent: sent.data.id === replayed.data.id,
      },
      task: { name: task.name, status: task.status, type: task.type },
      artifact: { id: artifact.artifactId, archiveDigest },
      credential: { referenceCount: usage.total, host: id(1) },
      graph: {
        revision: graph.revision,
        published: graph.publishedVersion,
        draftStart: startName(graph.draft),
        publishedStart: startName(published.definition),
      },
      errors,
      logEvents: [first, resume],
    });
    if (stage === 'first') {
      await require('./performance.cjs')({
        app,
        db,
        api,
        cookie,
        request,
        user: (await request('/auth/me')).data.id,
        out,
      });
      await require('./browser.cjs')({ origin, cookie, project, out, taskId: id(3) });
    }
  } finally {
    await app.close();
  }
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
