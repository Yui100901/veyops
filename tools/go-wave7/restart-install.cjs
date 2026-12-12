const { seedRetentionArchive } = require('./retention-archive-fixture.cjs');
const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { createHash, randomBytes, randomUUID } = require('node:crypto');
const { once } = require('node:events');
const fs = require('node:fs/promises');
const net = require('node:net');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');

async function request(origin, path, cookie = '', body) {
  const r = await fetch(origin + '/api/v1' + path, {
    method: body ? 'POST' : 'GET',
    headers: { cookie, origin, 'content-type': 'application/json' },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(5000),
  });
  assert.ok(r.ok, path + ' returned ' + r.status);
  return r;
}
async function login(origin, password) {
  const r = await request(origin, '/auth/login', '', { username: 'root', password });
  const cookie = r.headers.getSetCookie()[0]?.split(';')[0];
  assert.ok(cookie?.startsWith('veyops_session='));
  return cookie;
}
async function withHost(command, args, env, verify) {
  const socket = net.createServer().listen(0, '127.0.0.1');
  await once(socket, 'listening');
  const port = socket.address().port;
  await new Promise((resolve) => socket.close(resolve));
  const origin = 'http://127.0.0.1:' + port;
  const child = spawn(command, args, {
    env: {
      ...env,
      HOST: '127.0.0.1',
      PORT: String(port),
      GO_CONTROL_MODULES: 'auth,credentials,task-logs',
      GO_READ_ROUTES: '',
      TS_UPSTREAM: args.includes('--standalone') ? 'invalid-nest-origin' : 'http://127.0.0.1:1',
    },
    stdio: ['ignore', 'ignore', 'inherit'],
  });
  const exit = once(child, 'exit');
  try {
    const deadline = Date.now() + 10000;
    for (;;) {
      assert.ok(child.exitCode === null && !child.signalCode, 'Host exited before readiness');
      const ready = await fetch(origin + '/api/v1/auth/me', {
        signal: AbortSignal.timeout(500),
      }).catch(() => undefined);
      if (ready) {
        await ready.body?.cancel();
        if (ready.status === 401) break;
      }
      assert.ok(Date.now() < deadline, 'Authentication route did not become ready');
      await delay(50);
    }
    await verify(origin);
  } finally {
    let expired = false;
    const timeout = setTimeout(() => {
      expired = true;
      child.kill('SIGKILL');
    }, 8000);
    try {
      if (child.exitCode === null && !child.signalCode) child.kill('SIGTERM');
      const [code, signal] = await exit;
      assert.ok(!expired, 'Host failed to stop');
      assert.ok(
        code === 0 ||
          ((command === process.execPath || process.platform === 'win32') && signal === 'SIGTERM'),
        'Unexpected host exit: ' + (signal ?? code),
      );
    } finally {
      clearTimeout(timeout);
    }
  }
}
const digest = async (path) =>
  createHash('sha256')
    .update(await fs.readFile(path))
    .digest('hex');
function pgEnv(connection) {
  const u = new URL(connection);
  return {
    ...process.env,
    PGHOST: u.hostname,
    PGPORT: u.port || '5432',
    PGUSER: decodeURIComponent(u.username),
    PGPASSWORD: decodeURIComponent(u.password),
    PGSSLMODE: u.searchParams.get('sslmode') || process.env.PGSSLMODE,
  };
}

// Generate every database name here. The supplied test database is only used
// for administrative connections and never receives application data or DDL.
async function withDatabases(driver, work) {
  if (driver === 'sqlite') return work({});
  assert.equal(driver, 'postgres');
  assert.ok(process.env.VEYOPS_TEST_POSTGRES_URL, 'A PostgreSQL test server is required');
  const { Client } = require('pg');
  const url = new URL(process.env.VEYOPS_TEST_POSTGRES_URL);
  const admin = new Client({ connectionString: url.href });
  await admin.connect();
  const names = [];
  try {
    const urls = {};
    for (const phase of ['source', 'fresh', 'upgrade']) {
      const name = 'veyops_restart_' + randomUUID().replaceAll('-', '');
      await admin.query('CREATE DATABASE ' + name + ' TEMPLATE template0');
      names.push(name);
      const target = new URL(url);
      target.pathname = '/' + name;
      urls[phase] = target.href;
    }
    await work(urls);
  } finally {
    try {
      for (const name of names.reverse())
        await admin.query('DROP DATABASE ' + name + ' WITH (FORCE)');
    } finally {
      await admin.end();
    }
  }
}

async function main(driver, urls) {
  assert.ok(
    process.env.VEYOPS_BINARY && process.env.VEYOPS_FROZEN_ROOT,
    'Set VEYOPS_BINARY and VEYOPS_FROZEN_ROOT',
  );
  const binary = resolve(process.env.VEYOPS_BINARY);
  const frozen = resolve(process.env.VEYOPS_FROZEN_ROOT);
  assert.ok(
    execFileSync('git', ['-C', frozen, 'rev-parse', 'HEAD'], { encoding: 'utf8' }).trim() ===
      '4757176a9e33888eb86dceee6f0e86a2789b6f1f',
    'Expected the frozen migration baseline',
  );
  const root = await fs.mkdtemp(join(tmpdir(), 'veyops-restart-'));
  const password = randomUUID();
  const common = {
    ...process.env,
    NODE_ENV: 'production',
    WORKER_ENABLED: 'false',
    TASK_EXECUTOR: 'ts',
    DATABASE_CLIENT: driver,
    DATABASE_URL: '',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  };
  const at = (phase, dir) => ({
    ...common,
    DATA_DIR: dir,
    DATABASE_PATH: join(dir, 'app.db'),
    DATABASE_URL: urls[phase] || '',
  });
  const originalHost = [join(frozen, 'apps/api/dist/main.js')];
  const source = join(root, 'source');
  const marker = randomBytes(32);
  try {
    await fs.mkdir(source);
    execFileSync(
      process.execPath,
      [join(frozen, 'tools/migration-baseline/capture.cjs'), 'seed', source],
      { cwd: frozen, env: at('source', source), stdio: 'inherit' },
    );
    const retiredKey = randomUUID() + '.tar.gz';
    const archivePreview = await seedRetentionArchive(at('source', source), retiredKey);
    await fs.writeFile(join(source, 'artifacts', retiredKey), marker);
    const previewPath = '/artifact-retention/preview';
    const record = archivePreview.candidates[0].artifactIds[0];
    const artifactViews = async (origin, cookie) => {
      const read = async (path) => (await (await request(origin, path, cookie)).json()).data;
      const list = await read('/artifacts?recordId=' + record);
      assert.equal(list.length, 1);
      assert.equal(list[0].id, record);
      const detail = await read('/artifacts/' + record);
      const choices = await read(
        '/artifacts/choices?purpose=DEPLOY&projectId=' + list[0].projectId + '&recordId=' + record,
      );
      const preview = await request(origin, previewPath, cookie, { artifacts: [{ artifactId: record }] });
      assert.equal(preview.status, 201);
      const cleanup = (await preview.json()).data;
      assert.match(cleanup.planDigest, /^[a-f0-9]{64}$/);
      return { list, detail, choices, cleanup };
    };
    let oldCookie, baselineViews, oldConversation;
    await withHost(process.execPath, originalHost, at('source', source), async (origin) => {
      oldCookie = await login(origin, password);
      baselineViews = await artifactViews(origin, oldCookie);
      oldConversation = (await (await request(origin, '/ai/conversations', oldCookie, {title: 'Before handoff'})).json()).data.id;
      assert.deepEqual((await (await request(origin, previewPath, oldCookie)).json()).data, archivePreview);
    });
    await fs.mkdir(join(source, 'workspace'), { recursive: true });
    await fs.writeFile(join(source, 'workspace', 'release.marker'), marker);
    const { credential } = JSON.parse(await fs.readFile(join(source, 'fixture.json'), 'utf8'));
    const backup = driver === 'sqlite' ? join(source, 'app.db') : join(root, 'baseline.dump');
    if (driver === 'postgres') {
      execFileSync('pg_dump', ['--format=custom', '--file', backup], {
        env: { ...pgEnv(urls.source), PGDATABASE: new URL(urls.source).pathname.slice(1) },
      });
    }
    const original = await digest(backup);
    for (const mode of ['fresh', 'upgrade']) {
      const target = join(root, mode);
      let cookie, credentialId, newCredential;
      if (mode === 'upgrade') {
        await fs.cp(source, target, { recursive: true });
        if (driver === 'postgres') {
          execFileSync(
            'pg_restore',
            [
              '--exit-on-error',
              '--no-owner',
              '--no-privileges',
              '--single-transaction',
              '--dbname',
              new URL(urls.upgrade).pathname.slice(1),
              backup,
            ],
            { env: pgEnv(urls.upgrade) },
          );
        }
        cookie = oldCookie;
        credentialId = credential;
      } else {
        await fs.mkdir(target);
      }
      const env = at(mode, target);
      execFileSync(binary, ['migrate'], { env, stdio: 'inherit' });
      for (let boot = 0; boot < 3; boot++)
        await withHost(binary, ['serve'], env, async (origin) => {
          if (boot === 0 && process.env.WEB_DIST) {
            const html = await (await fetch(origin + '/')).text();
            const script = html.match(/<script\b[^>]*\bsrc="(\/assets\/[^"]+)"/);
            assert.ok(script, 'React entry script missing in the installation');
            const asset = await fetch(origin + script[1]);
            assert.equal(asset.status, 200);
            assert.match(asset.headers.get('content-type'), /javascript/);
            await asset.body.cancel();
          }
          if (boot === 0) {
            if (mode === 'fresh') cookie = await login(origin, password);
            await request(origin, '/auth/dismiss-password-reminder', cookie, {});
            const r = await request(origin, '/credentials', cookie, {
              name: 'Restart fixture',
              type: 'SSH_PASSWORD',
              secret: { password: randomUUID() },
            });
            newCredential = (await r.json()).data.id;
            credentialId ??= newCredential;
          }
          const user = (await (await request(origin, '/auth/me', cookie)).json()).data;
          assert.equal(user.username, 'root');
          const uses = (
            await (await request(origin, '/credentials/' + credentialId + '/usage', cookie)).json()
          ).data;
          assert.equal(uses.total, mode === 'upgrade' ? 1 : 0);
          if (mode === 'upgrade') {
            const logs = (
              await (
                await request(origin, '/tasks/10000000-0000-4000-8000-000000000003/logs', cookie)
              ).json()
            ).data;
            assert.equal(logs.content, '历史任务完成\n');
            assert.equal(logs.nextOffset, Buffer.byteLength(logs.content));
            assert.deepEqual(
              await fs.readFile(join(target, 'workspace', 'release.marker')),
              marker,
            );
            assert.equal(
              await fs.readFile(join(target, 'artifacts', 'fixture.txt'), 'utf8'),
              'synthetic workspace artifact\n',
            );
          }
        });
      const retiredFile = join(target, 'artifacts', retiredKey);
      if (mode === 'upgrade') assert.deepEqual(await fs.readFile(retiredFile), marker);
      const standalone = {
        ...env,
        TASK_EXECUTOR: 'go',
        WORKER_ENABLED: 'true',
        VEYOPS_AI_AGENT_ENABLED: 'false',
      };
      let graphPath, saved, deleted;
      for (let boot = 0; boot < 3; boot++) {
        await withHost(binary, ['serve', '--standalone'], standalone, async (origin) => {
          const deadline = Date.now() + 10000;
          for (;;) {
            const response = await fetch(origin + '/readyz/worker', {
              signal: AbortSignal.timeout(1000),
            });
            if (response.ok && (await response.json()).ready) break;
            assert.ok(Date.now() < deadline, 'Embedded worker failed to become ready');
            await delay(50);
          }
          if (mode === 'upgrade') {
            while (await fs.stat(retiredFile).catch((error) => {
              if (error.code === 'ENOENT') return null;
              throw error;
            })) {
              assert.ok(Date.now() < deadline, 'Standalone worker did not finish archive retirement');
              await delay(50);
            }
            assert.deepEqual(await fs.readFile(join(source, 'artifacts', retiredKey)), marker);
          }
          const api = async (path, body) =>
            (await (await request(origin, path, cookie, body)).json()).data;
          assert.deepEqual(await api(previewPath), mode === 'upgrade' ? archivePreview : {total: 0, candidates: []});
          assert.ok((await api('/ai/policies')).system);
          if (mode === 'upgrade') {
            assert.deepEqual(await artifactViews(origin, cookie), baselineViews);
          }
          if (boot === 0) {
            deleted = mode === 'upgrade' ? oldConversation : (await api('/ai/conversations', { title: 'Discard' })).id;
            const response = await fetch(origin + '/api/v1/ai/conversations/' + deleted, {
              method: 'DELETE',
              headers: { cookie, origin },
              signal: AbortSignal.timeout(5000),
            });
            assert.equal(response.status, 204);
            assert.equal(await response.text(), '');
          }
          assert.ok(!(await api('/ai/conversations')).some((c) => c.id === deleted));
          assert.equal((await api('/auth/me')).username, 'root');
          if (boot === 0) {
            const project = await api('/projects', { name: 'Standalone release', slug: 'standalone-release' });
            graphPath = '/projects/' + project.id + '/execution-graph';
            const draft = await api(graphPath);
            assert.equal(draft.firstReleaseAvailable, true);
            saved = await api(graphPath + '/draft/first-release', {
              expectedRevision: draft.revision,
              wholeWorkspace: true,
              buildCommand: 'make',
              deployCommand: 'make install',
            });
            assert.equal(saved.revision, draft.revision + 1);
          }
          assert.deepEqual(await api(graphPath), saved);
          assert.deepEqual(await api(graphPath + '/triggers'), []);
          if (mode === 'upgrade') {
            assert.equal((await api('/tasks/10000000-0000-4000-8000-000000000003/logs')).content, '历史任务完成\n');
          }
          const missing = await fetch(origin + '/api/v1/missing-standalone-route');
          assert.equal(missing.status, 404);
          assert.equal((await missing.json()).error.code, 'HTTP_404');
        });
      }
      if (mode === 'upgrade') {
        // Drain the Go host first; start the original reader on the upgraded
        // database, preserving writes made after the copy was restored.
        await withHost(process.execPath, originalHost, env, async (origin) => {
          assert.deepEqual(await artifactViews(origin, cookie), baselineViews);
          const conversations = (await (await request(origin, '/ai/conversations', cookie)).json()).data;
          assert.ok(!conversations.some((c) => c.id === deleted));
          assert.deepEqual((await (await request(origin, previewPath, cookie)).json()).data, archivePreview);
          assert.equal(
            (await (await request(origin, '/auth/me', cookie)).json()).data.username,
            'root',
          );
          assert.equal(
            (
              await (
                await request(origin, '/credentials/' + newCredential + '/usage', cookie)
              ).json()
            ).data.total,
            0,
          );
          assert.equal(
            (
              await (
                await request(origin, '/tasks/10000000-0000-4000-8000-000000000003/logs', cookie)
              ).json()
            ).data.content,
            '历史任务完成\n',
          );
        });
      }
      console.log(
        driver,
        mode,
        'passed initial boot and two restarts',
        mode === 'upgrade' ? 'and rollback reads after new Go writes' : '',
      );
    }
    assert.equal(await digest(backup), original, 'Backup database was modified');
  } finally {
    await fs.rm(root, { recursive: true, force: true });
  }
}
withDatabases(process.argv[2], (urls) => main(process.argv[2], urls)).catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
