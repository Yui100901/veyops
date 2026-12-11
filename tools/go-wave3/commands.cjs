const assert = require('node:assert/strict');
const { once } = require('node:events');
const { appendFile, mkdtemp, rm } = require('node:fs/promises');
const http = require('node:http');
const { join } = require('node:path');
const { tmpdir } = require('node:os');
const { generateKeyPairSync, createHash, randomBytes, randomUUID } = require('node:crypto');
const { execFileSync } = require('node:child_process');
const { setTimeout: delay } = require('node:timers/promises');
const { Server, utils } = require('ssh2');
const { workerGateway } = require('./gateway.cjs');

async function eventually(fn) {
  for (let i = 0; i < 150; i++) {
    const result = await fn();
    if (result) return result;
    await delay(100);
  }
  assert.fail('Timed out awaiting task receipt');
}
async function run(driver, url) {
  let heldPlanStep;
  const data = await mkdtemp(join(tmpdir(), 'veyops-worker-'));
  const secret = randomBytes(24).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: driver,
    DATABASE_URL: url || '',
    DATA_DIR: data,
    DATABASE_PATH: join(data, 'app.db'),
    ADMIN_PASSWORD: randomUUID(),
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
  });
  const { Logger } = require('@nestjs/common');
  Logger.overrideLogger(false);
  const { createApp } = require('../../apps/api/dist/bootstrap');
  const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
  const key = generateKeyPairSync('rsa', { modulusLength: 2048 }).privateKey.export({
    type: 'pkcs1',
    format: 'pem',
  });
  const fingerprint = createHash('sha256').update(utils.parseKey(key).getPublicSSH()).digest('hex');
  // The monitor fixture imports the API's DATA_DIR singleton. Load it after isolating this run.
  const { monitorFixture } = require('./monitor-concurrency.cjs');
  const monitor = monitorFixture(data);
  const clients = new Set(),
    dispatched = [];
  let slowStream;
  const ssh = new Server({ hostKeys: [key] }, (client) => {
    clients.add(client);
    client.on('error', () => {}).on('close', () => clients.delete(client));
    let host;
    client
      .on('authentication', (auth) => {
        if (auth.method !== 'password' || auth.password !== secret || auth.username === 'revoked')
          return auth.reject(['password']);
        host = auth.username;
        auth.accept();
      })
      .on('ready', () =>
        client.on('session', (accept) =>
          accept()
            .on('pty', (ok) => ok())
            .on('exec', (acceptExec, reject, { command }) => {
              if (monitor.serve(command, acceptExec)) return;
              if (
                ![
                  'fixture-output',
                  'fixture-plan-hold',
                  'fixture-plan-output',
                  'fixture-pending',
                  'fixture-delivery-hold',
                  'fixture-delivery-output',
                  'stty -echo 2>/dev/null || true\nfixture-input',
                ].includes(command)
              )
                return reject();
              const channel = acceptExec();
              dispatched.push([host, command]);
              channel.on('error', () => {});
              if (command === 'fixture-plan-hold') {
                heldPlanStep = channel;
                return;
              }
              if (command.endsWith('fixture-input')) {
                channel.write('请输入: ');
                channel.on('data', (data) => {
                  channel.write('收到 ' + data.toString());
                  channel.exit(0);
                  channel.end();
                });
                return;
              }
              if (command === 'fixture-pending' || command === 'fixture-delivery-hold') {
                channel.write('执行中\n');
                return;
              }
              channel.write('中文 ' + secret.slice(0, 8));
              channel.write(secret.slice(8) + '\n');
              channel.stderr.write('access_token=sensitive-fixture\n');
              channel.exit(host === 'failed' ? 7 : 0);
              channel.end();
            }),
        ),
      );
  });
  let app,
    gateway,
    cookie = '';
  try {
    ssh.listen(0, '127.0.0.1');
    await once(ssh, 'listening');
    app = await createApp();
    await app.listen(0, '127.0.0.1');
    const db = app.get(DatabaseService).db;
    gateway = await workerGateway(
      process.env.VEYOPS_BINARY,
      await app.getUrl(),
      'servers,operation-plans,task-logs,config-file-results,command-input,operation-schedules,monitor-sampling,monitor-snapshots,mount-directories',
    );
    const request = (path, body, headers = {}) =>
      fetch(gateway.origin + '/api/v1' + path, {
        method: body ? 'POST' : 'GET',
        headers: { cookie, 'content-type': 'application/json', ...headers },
        body: body && JSON.stringify(body),
      });
    async function json(path, body) {
      const r = await request(path, body);
      const value = await r.json();
      assert.ok(r.ok, path + ' ' + JSON.stringify(value));
      return value.data;
    }
    let login = await request('/auth/login', {
      username: 'root',
      password: process.env.ADMIN_PASSWORD,
    });
    assert.equal(login.status, 201);
    cookie = login.headers.getSetCookie()[0].split(';')[0];
    const password = randomUUID();
    await json('/auth/change-password', {
      currentPassword: process.env.ADMIN_PASSWORD,
      newPassword: password,
    });
    login = await request('/auth/login', { username: 'root', password });
    cookie = login.headers.getSetCookie()[0].split(';')[0];
    const loadFlag = process.argv.indexOf('--log-subscriber-report');
    if (loadFlag !== -1) {
      const { measureLogSubscribers } = require('../go-wave7/log-subscribers.cjs');
      await measureLogSubscribers({
        db, data, origins: { ts: await app.getUrl(), go: gateway.origin }, cookie, driver,
        output: process.argv[loadFlag + 1],
      });
      return;
    }
    const cred = await json('/credentials', {
      name: 'fixture',
      type: 'SSH_PASSWORD',
      secret: { password: secret },
    });
    const hostLoad = process.argv.indexOf('--host-load-report');
    const usernames =
      hostLoad === -1
        ? ['pass', 'failed', 'revoked']
        : Array.from({ length: 50 }, (_, i) => 'host-' + (i + 1));
    const servers = usernames.map((username) => ({
      id: randomUUID(),
      name: username,
      username,
      host: '127.0.0.1',
      port: ssh.address().port,
      credential_id: cred.id,
      host_key_fingerprint: fingerprint,
      created_at: Date.now(),
      updated_at: Date.now(),
    }));
    await db.insertInto('servers').values(servers).execute();
    if (process.argv.includes('--worker-handoff')) {
      await require('../go-wave7/worker-handoff.cjs').handoff({app,db,gateway,server:servers[0],cookie,dispatched});
      return;
    }
    if (hostLoad !== -1) {
      const { measureHostLoad } = require('../go-wave7/host-load.cjs');
      await measureHostLoad({
        db,
        app,
        gateway,
        cookie,
        servers,
        dispatched,
        driver,
        output: process.argv[hostLoad + 1],
      });
      return;
    }
    const ids = servers.map((s) => s.id);
    // Edit the plan through the API while its first SSH step is still running.
    const definition = {
      name: 'Frozen during execution',
      steps: [
        { name: 'hold', command: 'fixture-plan-hold' },
        { name: 'original', command: 'fixture-plan-output' },
      ],
    };
    const frozen = await json('/operation-plans', definition);
    const planPath = '/operation-plans/' + frozen.id;
    const input = { confirmed: true, version: frozen.version, serverIds: [ids[0]] };
    const frozenPreview = await json(planPath + '/preview', input);
    const runInput = {
      ...input,
      expectedPlanRevision: frozenPreview.planRevision,
      expectedTargetHash: frozenPreview.targetHash,
      expectedConfigurationHash: frozenPreview.configurationHash,
      idempotencyKey: randomUUID(),
    };
    const firstCall = dispatched.length;
    const frozenRun = await json(planPath + '/run', runInput);
    await eventually(() => heldPlanStep);
    try {
      const edit = await fetch(gateway.origin + '/api/v1' + planPath, {
        method: 'PATCH',
        headers: { cookie, 'content-type': 'application/json' },
        body: JSON.stringify({
          ...definition,
          steps: [{ name: 'replacement', command: 'fixture-pending' }],
        }),
      });
      assert.equal(edit.status, 200);
      assert.equal((await json(planPath + '/run', runInput)).id, frozenRun.id);
      assert.equal(
        (await request(planPath + '/run', { ...runInput, idempotencyKey: randomUUID() })).status,
        409,
      );
    } finally {
      heldPlanStep.exit(0);
      heldPlanStep.end();
    }
    await eventually(async () => (await json('/tasks/' + frozenRun.id)).status === 'SUCCESS');
    assert.deepEqual(dispatched.slice(firstCall), [
      ['pass', 'fixture-plan-hold'],
      ['pass', 'fixture-plan-output'],
    ]);
    const preview = await json('/commands/preview', { serverIds: ids });
    assert.deepEqual(
      require('../../internal/control/operation_presets.json'),
      require('../../apps/api/dist/modules/operation-plans/plan-templates').planTemplates,
    );
    const catalog = await json('/operation-plans');
    const upstreamPlans = await fetch((await app.getUrl()) + '/api/v1/operation-plans', {
      headers: { cookie },
    }).then((result) => result.json());
    for (const plan of catalog) {
      assert.deepEqual(
        plan,
        upstreamPlans.data.find(({ id }) => id === plan.id),
      );
    }
    const preset = catalog.find((plan) => plan.sharedExecution === false);
    assert.ok(preset);
    const shared = await json('/operation-plans', { name: 'Shared graph', canvas: preset.canvas });
    assert.equal(shared.sharedExecution, true);
    const graphInput = { confirmed: true, serverIds: [ids[0]], version: shared.version };
    const proposal = await json('/operation-plans/' + shared.id + '/preview', graphInput);
    assert.ok(proposal.graph.configurationHash);
    assert.equal(proposal.planRevision, shared.version);
    await require('./delivery-slots.cjs').verifyDeliverySlots({
      app, db, cookie, json, eventually, shared, ids,
    });
    if (process.argv.includes('--delivery-slots')) return;

    const schedule = {
      name: 'Scheduled shared graph',
      kind: 'OPERATION_PLAN',
      sourceId: shared.id,
      sourceVersion: shared.version,
      timing: { type: 'INTERVAL', intervalSeconds: 3600, timeZone: 'UTC' },
      target: { serverIds: [ids[0]] },
    };
    const initial = await json('/operation-schedules/preview', schedule);
    const legacy = await fetch((await app.getUrl()) + '/api/v1/operation-schedules/preview', {
      method: 'POST',
      headers: { cookie, 'content-type': 'application/json' },
      body: JSON.stringify(schedule),
    }).then((r) => r.json());
    assert.notEqual(initial.configurationHash, legacy.data.configurationHash);
    assert.deepEqual(initial.steps, legacy.data.steps);
    const card = await json('/operation-schedules', {
      ...schedule,
      enabled: false,
      expectedConfigurationHash: initial.configurationHash,
    });
    assert.equal(card.status, 'DISABLED');
    const recheck = await json('/operation-schedules/' + card.id + '/preview', schedule);
    const enabled = await json('/operation-schedules/' + card.id + '/enable', {
      expectedConfigurationHash: recheck.configurationHash,
    });
    assert.equal(enabled.status, 'ENABLED');
    assert.deepEqual(enabled.approvedTargetIds, [ids[0]]);

    const confirmed = {
      command: 'fixture-output',
      serverIds: ids,
      confirmed: true,
      expectedTargetHash: preview.targetHash,
      maxParallel: 3,
      confirmationId: randomUUID(),
    };
    const [submitted, repeated] = await Promise.all([
      json('/commands/execute', confirmed),
      json('/commands/execute', confirmed),
    ]);
    assert.equal(submitted.id, repeated.id);
    assert.equal(
      (await request('/commands/execute', { ...confirmed, command: 'different' })).status,
      409,
    );
    const status = async (id) =>
      (await db.selectFrom('tasks').select('status').where('id', '=', id).executeTakeFirstOrThrow())
        .status;
    await eventually(async () => {
      const state = await status(submitted.id);
      if (!['PENDING', 'RUNNING', 'PARTIAL_FAILED'].includes(state)) {
        const targets = await db
          .selectFrom('task_targets')
          .select(['status', 'error_summary'])
          .where('task_id', '=', submitted.id)
          .execute();
        assert.fail(JSON.stringify({ state, targets }));
      }
      return state === 'PARTIAL_FAILED';
    });
    const rows = await db
      .selectFrom('task_targets')
      .selectAll()
      .where('task_id', '=', submitted.id)
      .execute();
    assert.equal(rows.find((x) => x.server_id === ids[1]).exit_code, 7);
    assert.equal(
      JSON.parse(rows.find((x) => x.server_id === ids[2]).result_json).sshFailure,
      'AUTHENTICATION',
    );
    const path = '/tasks/' + submitted.id;
    const presented = await json(path + '/targets');
    const failed = presented.find((target) => target.serverId === ids[1]);
    assert.equal(failed.canRetry, true);
    assert.equal(
      presented.find((target) => target.serverId === ids[2]).sshFailure,
      'AUTHENTICATION',
    );
    assert.ok((await json(path + '/steps')).length);
    const retryPath = path + '/targets/' + failed.id + '/retry';
    const single = await json(retryPath, { confirmed: true });
    assert.equal(single.id, (await json(retryPath, { confirmed: true })).id);

    const logs = await json(path + '/logs');
    assert.equal(Buffer.byteLength(logs.content), logs.nextOffset);
    assert.ok(logs.content.includes('中文 [REDACTED]'));
    assert.ok(!logs.content.includes(secret) && !logs.content.includes('sensitive-fixture'));
    const pos = Buffer.byteLength(logs.content.split('中文')[0]);
    const sse = await request(path + '/logs/stream?offset=0', undefined, {
      'Last-Event-ID': String(pos),
    });
    assert.equal(sse.status, 200);
    const messages = (await sse.text())
      .split('\n')
      .filter((x) => x.startsWith('data: '))
      .map((x) => JSON.parse(x.slice(6)));
    assert.equal(messages[0].content, Buffer.from(logs.content).subarray(pos).toString());
    assert.equal(messages.at(-1).complete, true);
    const targetLog = await json(
      path + '/targets/' + rows.find((x) => x.server_id === ids[0]).id + '/logs',
    );
    assert.match(targetLog.content, /中文/);
    assert.equal((await request(path + '/logs', undefined, { cookie: '' })).status, 401);
    const selected = { sourceTaskId: submitted.id, serverIds: ids.slice(1) };
    const retryPreview = await json('/commands/preview', selected);
    const retry = await json('/commands/execute', {
      ...selected,
      command: 'fixture-output',
      expectedTargetHash: retryPreview.targetHash,
      confirmationId: randomUUID(),
      confirmed: true,
    });
    await eventually(async () => (await status(retry.id)) === 'FAILED');
    const retried = await db
      .selectFrom('task_targets')
      .select('server_id')
      .where('task_id', '=', retry.id)
      .execute();
    assert.deepEqual(retried.map((t) => t.server_id).sort(), ids.slice(1).sort());
    assert.equal(
      dispatched.filter(([host, c]) => host === 'pass' && c === 'fixture-output').length,
      1,
    );
    // Leave one real TCP subscriber paused at the start of a log much larger
    // than its receive buffer. A second client resumes near the UTF-8 tail.
    const { log_file_key: storedKey } = await db
      .selectFrom('tasks')
      .select('log_file_key')
      .where('id', '=', submitted.id)
      .executeTakeFirstOrThrow();
    let logSize = logs.nextOffset;
    if (process.env.PLAYWRIGHT_MODULE) {
      const { browserLog } = require('./browser-log.cjs');
      // Put the real redacted SSH output across the Go reader's 256 KiB UTF-8 boundary.
      const boundary = (256 << 10) - 1;
      const size = boundary - logSize;
      const line = '.'.repeat(127) + '\n';
      const padding = line.repeat(Math.ceil(size / line.length)).slice(0, size);
      const tail = logs.content.slice(logs.content.indexOf('中文 [REDACTED]'));
      await appendFile(join(data, storedKey), padding + tail);
      await browserLog(gateway.origin, cookie, path, logs.content + padding, tail);
      logSize = boundary + Buffer.byteLength(tail);
    }
    const filler = Buffer.alloc(12 << 20, 65);
    await appendFile(join(data, storedKey), Buffer.concat([filler, Buffer.from('中文尾部')]));
    slowStream = http.get(gateway.origin + '/api/v1' + path + '/logs/stream', {
      headers: { cookie },
    });
    const [paused] = await once(slowStream, 'response');
    assert.equal(paused.statusCode, 200);
    paused.pause();
    const resumedLog = await request(path + '/logs/stream', undefined, {
      'Last-Event-ID': String(logSize + filler.length),
    });
    const resumedText = await resumedLog.text();
    assert.match(resumedText, /中文尾部/);
    assert.match(resumedText, /"complete":true/);
    const interactive = await json('/commands/execute', {
      command: 'fixture-input',
      serverIds: [ids[0]],
      confirmed: true,
      interactive: true,
    });
    await eventually(() => dispatched.some(([, cmd]) => cmd.endsWith('fixture-input')));
    await eventually(async () =>
      (await json('/tasks/' + interactive.id + '/logs')).content.includes('请输入: '),
    );
    const inputSecret = 'terminal-' + randomUUID();
    const inputPath = '/commands/' + interactive.id + '/input';
    const inputRequest = { input: inputSecret, requestId: randomUUID() };
    // Drop the first HTTP acknowledgement without consuming it. Reissue the
    // same intent on two connections, including after the worker dequeues it.
    const dropped = http.request(gateway.origin + '/api/v1' + inputPath, {
      method: 'POST',
      headers: { cookie, 'Content-Type': 'application/json' },
    });
    const received = once(dropped, 'response');
    dropped.end(JSON.stringify(inputRequest));
    const [ack] = await received;
    assert.equal(ack.statusCode, 201);
    ack.destroy();
    const [sent, same] = await Promise.all([
      json(inputPath, inputRequest),
      json(inputPath, inputRequest),
    ]);
    assert.deepEqual(sent, same);
    assert.equal(sent.targetIds.length, 1);
    await eventually(async () => (await status(interactive.id)) === 'SUCCESS');
    assert.deepEqual(await json(inputPath, inputRequest), sent);
    const nestResponse = await fetch((await app.getUrl()) + '/api/v1' + inputPath, {
      method: 'POST',
      headers: { cookie, 'Content-Type': 'application/json' },
      body: JSON.stringify(inputRequest),
    });
    assert.equal(nestResponse.status, 201);
    assert.deepEqual((await nestResponse.json()).data, sent);
    const audits = await db
      .selectFrom('audit_logs')
      .select('details_json')
      .where('action', '=', 'command.input')
      .where('resource_id', '=', interactive.id)
      .execute();
    assert.equal(audits.length, 1);
    assert.ok(!audits[0].details_json.includes(inputSecret));
    assert.equal(
      (
        await db
          .selectFrom('interactive_command_inputs')
          .select('id')
          .where('task_target_id', '=', sent.targetIds[0])
          .execute()
      ).length,
      0,
    );
    slowStream.destroy();
    const output = await json('/tasks/' + interactive.id + '/logs');
    assert.match(output.content, /收到 \[REDACTED\]/);
    assert.ok(!output.content.includes(inputSecret));
    const stale = await json('/commands/execute', {
      command: 'fixture-input',
      serverIds: [ids[0]],
      confirmed: true,
      interactive: true,
    });
    await eventually(async () =>
      (await json('/tasks/' + stale.id + '/logs')).content.includes('请输入: '),
    );
    const original = servers[0].host_key_fingerprint;
    await db
      .updateTable('servers')
      .set({ host_key_fingerprint: '0'.repeat(64) })
      .where('id', '=', ids[0])
      .execute();
    try {
      await json('/commands/' + stale.id + '/input', {
        input: inputSecret,
        requestId: randomUUID(),
      });
      await eventually(async () => (await status(stale.id)) === 'NEEDS_ATTENTION');
      const log = await json('/tasks/' + stale.id + '/logs');
      assert.ok(!log.content.includes('收到') && !log.content.includes(inputSecret));
    } finally {
      await db
        .updateTable('servers')
        .set({ host_key_fingerprint: original })
        .where('id', '=', ids[0])
        .execute();
    }
    const pending = await json('/commands/execute', {
      command: 'fixture-pending',
      serverIds: [ids[0]],
      confirmed: true,
    });
    await eventually(() => dispatched.some(([, c]) => c === 'fixture-pending'));
    if (process.platform === 'linux') {
      await monitor.verify({ db, server: servers[0], taskId: pending.id, request, eventually });
    } else {
      console.log('Skipping Linux /proc and mount namespace sampling on', process.platform);
    }
    await gateway.stop('SIGKILL');
    // Advance expiry explicitly so the crash exercise need not sleep one lease interval.
    await db
      .updateTable('tasks')
      .set({ lease_expires_at: 0 })
      .where('id', '=', pending.id)
      .execute();
    await db
      .updateTable('system_settings')
      .set({ updated_at: 0 })
      .where('key', '=', 'worker:sqlite-owner')
      .execute();
    await gateway.start();
    await eventually(async () => (await status(pending.id)) === 'NEEDS_ATTENTION');
    assert.equal(dispatched.filter(([, c]) => c === 'fixture-pending').length, 1);
    const steps = await db
      .selectFrom('task_steps')
      .select('status')
      .where('task_id', '=', pending.id)
      .execute();
    assert.deepEqual(steps, [{ status: 'NEEDS_ATTENTION' }]);
    const { crashBoundaries } = require('./crash-boundaries.cjs');
    await crashBoundaries({ db, driver, gateway, json, host: ids[0], dispatched, eventually });
    console.log(
      driver,
      'HTTP confirmation, pinned SSH, failure summary, byte-offset SSE and SIGKILL recovery passed',
    );
  } finally {
    slowStream?.destroy();
    await gateway?.stop();
    await app?.close();
    for (const c of clients) c.end();
    await new Promise((resolve) => ssh.close(resolve));
    await rm(data, { recursive: true, force: true });
  }
}
async function main() {
  const d = process.argv[2];
  if (d === 'sqlite') return run('sqlite');
  if (d === 'postgres-isolated') return run('postgres', process.env.VEYOPS_ISOLATED_URL);
  assert.equal(d, 'postgres');
  assert.ok(process.env.VEYOPS_TEST_POSTGRES_URL);
  const { withIsolatedPostgres } = require('../../apps/api/dist/tests/helpers/isolated-postgres');
  await withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL, async (url) =>
    execFileSync(process.execPath, [__filename, 'postgres-isolated', ...process.argv.slice(3)], {
      stdio: 'inherit',
      env: { ...process.env, VEYOPS_ISOLATED_URL: url },
    }),
  );
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
