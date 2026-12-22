const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { randomBytes } = require('node:crypto');
const { once } = require('node:events');
const { createServer } = require('node:net');
const { promisify } = require('node:util');
const { execFile, execFileSync, spawn } = require('node:child_process');
const binary = resolve(process.env.VEYOPS_BINARY || 'veyops');
const root = resolve(__dirname, '../..');
const serviceId = '10000000-0000-4000-8000-000000000002';
const id = (i) => '20000000-0000-4000-8000-' + String(i).padStart(12, '0');
async function port() {
  const s = createServer();
  s.listen(0, '127.0.0.1');
  await once(s, 'listening');
  const n = s.address().port;
  await new Promise((r) => s.close(r));
  return n;
}
async function check(driver, dsn) {
  const dir = await fs.mkdtemp(join(tmpdir(), 'veyops-compare-'));
  Object.assign(process.env, {
    NODE_ENV: 'production',
    WORKER_ENABLED: 'false',
    COOKIE_SECURE: 'false',
    ADMIN_PASSWORD: randomBytes(18).toString('hex'),
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    DATABASE_CLIENT: driver,
    DATABASE_PATH: join(dir, 'app.db'),
    DATABASE_URL: dsn || '',
    DATA_DIR: dir,
  });
  let app, child, exit;
  try {
    const fixtureRoot = process.env.VEYOPS_FROZEN_ROOT || root;
    execFileSync(
      process.execPath,
      [join(fixtureRoot, 'tools/migration-baseline/capture.cjs'), 'seed', dir],
      { cwd: fixtureRoot, stdio: 'inherit' },
    );
    process.env.DATABASE_MIGRATION_OWNER = 'kysely';
    process.env.TS_BEHIND_GO_GATEWAY = 'true';
    const { Logger } = require('@nestjs/common');
    Logger.overrideLogger(false);
    const { createApp } = require('../../apps/api/dist/bootstrap');
    const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
    app = await createApp();
    await app.listen(0, '127.0.0.1');
    const old = await app.getUrl();
    const db = app.get(DatabaseService).db;
    const { project, credential } = JSON.parse(await fs.readFile(join(dir, 'fixture.json')));
    await db
      .updateTable('projects')
      .set({ tags_json: JSON.stringify(['运维', '50%']) })
      .where('id', '=', project)
      .execute();
    await db
      .insertInto('service_addresses')
      .values({
        id: id(4),
        name: '演示入口',
        service_id: serviceId,
        url: 'https://example.test/old',
        position: 0,
        binding_server_id: '10000000-0000-4000-8000-000000000001',
        binding_json: JSON.stringify({
          protocol: 'https',
          host: 'new.example.test',
          port: 443,
          path: '/app',
        }),
      })
      .execute();
    await db
      .insertInto('address_probes')
      .values({
        address_id: id(4),
        revision: 1,
        enabled: 1,
        interval_seconds: 60,
        failure_threshold: 2,
        certificate_days: 7,
        next_at: 0,
        lease_until: 0,
      })
      .execute();
    await require('./fixtures.cjs')(db, project, serviceId, id);
    // Test-only reference listener, with workers disabled. Seed the old schema before adoption.
    await Promise.all([1, 2].map(() => promisify(execFile)(binary, ['migrate'])));
    const n = await port(),
      origin = 'http://127.0.0.1:' + n;
    child = spawn(binary, ['serve'], {
      env: {
        ...process.env,
        HOST: '127.0.0.1',
        PORT: String(n),
        TS_UPSTREAM: old,
        GO_READ_ROUTES: 'portal,project-catalog,service-portal,service-portal/options,search',
      },
      stdio: 'inherit',
    });
    exit = once(child, 'exit');
    let ready = false;
    for (let i = 0; i < 100; i++) {
      if (child.exitCode !== null) throw Error('Go host exited');
      try {
        if ((await fetch(origin + '/api/v1/health')).ok) {
          ready = true;
          break;
        }
      } catch {}
      await new Promise((r) => setTimeout(r, 50));
    }
    assert.ok(ready);
    async function request(host, route, cookie = '', method = 'GET', data) {
      return fetch(host + '/api/v1' + route, {
        method,
        headers: { cookie, 'content-type': 'application/json', origin: host },
        body: JSON.stringify(data),
      });
    }
    async function login(user, pw) {
      const r = await request(origin, '/auth/login', '', 'POST', { username: user, password: pw });
      assert.equal(r.status, 201);
      return r.headers.getSetCookie()[0].split(';')[0];
    }
    async function compare(route, cookie = '', expected = 200) {
      const a = await request(old, route, cookie),
        b = await request(origin, route, cookie);
      assert.equal(a.status, expected, 'TS ' + route);
      assert.equal(b.status, expected, 'Go ' + route);
      const data = await a.json();
      assert.deepEqual(await b.json(), data, route);
      return data.data;
    }
    const admin = await login('root', process.env.ADMIN_PASSWORD);
    if (process.env.GO_CONTROL_MODULES?.split(',').includes('credentials')) {
      await require('../go-wave2/historical-credential.cjs')({
        db,
        origin,
        request,
        admin,
        credential,
      });
    }
    if (process.env.GO_CONTROL_MODULES?.split(',').includes('backups')) {
      await compare('/users', admin);
      await compare('/servers', admin);
      await compare('/credentials', admin);
      const created = await request(origin, '/backups', admin, 'POST');
      assert.equal(created.status, 201, await created.clone().text());
      const {
        data: { id },
      } = await created.json();
      await compare('/backups', admin);
      assert.equal(
        (await request(origin, '/backups/' + id + '/verify', admin, 'POST')).status,
        200,
      );
      const archive = await request(origin, '/backups/' + id + '/download', admin);
      assert.equal(archive.status, 200);
      assert.equal(archive.headers.get('content-type'), 'application/gzip');
      const bytes = Buffer.from(await archive.arrayBuffer());
      assert.equal(bytes.readUInt16BE(), 0x1f8b);
    }
    if (process.env.GO_CONTROL_MODULES?.split(',').includes('deployment-config')) {
      await require('../go-wave2/project-resources.cjs')({ db, old, origin, request, admin });
      const route = '/projects/' + project + '/variables';
      const initial = await compare(route, admin);
      const rows = [
        { key: 'a', value: 'mixed' },
        { key: 'A', isSecret: true, value: 'fixture-sensitive' },
        { key: 'A_B', value: '<a>&' },
        { key: 'aa', value: 'line\u2028next' },
      ];
      const put = await request(old, route, admin, 'PUT', {
        expectedRevision: initial.revision,
        variables: rows,
      });
      assert.equal(put.status, 200);
      const next = await compare(route, admin);
      const change = await request(origin, route, admin, 'PUT', {
        expectedRevision: next.revision,
        variables: [
          { key: 'A', isSecret: true, keepSecret: true },
          { key: 'a', value: 'changed' },
        ],
      });
      assert.equal(change.status, 200, await change.clone().text());
      await compare(route, admin);
      assert.equal(
        (
          await request(origin, route, admin, 'PUT', {
            expectedRevision: next.revision,
            variables: [],
          })
        ).status,
        409,
      );
      await compare('/projects/' + project + '/services', admin);
      await compare('/projects/' + project + '/services/' + serviceId, admin);
    }
    if (process.env.GO_CONTROL_MODULES?.split(',').includes('servers')) {
      const serverId = '10000000-0000-4000-8000-000000000001';
      await db
        .updateTable('servers')
        .set({ host_key_fingerprint: 'SHA256:' + 'z'.repeat(43) })
        .where('id', '=', serverId)
        .execute();
      const saved = await request(origin, '/saved-targets', admin, 'POST', {
        name: 'host preview',
        includeServerIds: [serverId],
      });
      assert.equal(saved.status, 201);
      const rule = (await saved.json()).data.id;
      for (const selection of [{ serverIds: [serverId, serverId] }, { savedTargetId: rule }]) {
        const outputs = [];
        for (const host of [old, origin]) {
          const response = await request(host, '/commands/preview', admin, 'POST', selection);
          assert.equal(response.status, 201, await response.clone().text());
          outputs.push((await response.json()).data);
        }
        assert.deepEqual(outputs[1], outputs[0]);
      }
    }
    if (process.env.GO_CONTROL_MODULES?.split(',').includes('auth')) {
      for (const [issuer, revoker] of [
        [old, origin],
        [origin, old],
      ]) {
        const user = 'session-' + randomBytes(4).toString('hex');
        const password = randomBytes(18).toString('hex');
        const created = await request(issuer, '/users', admin, 'POST', {
          username: user,
          role: 'OPERATOR',
          password,
        });
        assert.equal(created.status, 201);
        const userId = (await created.json()).data.id;
        const signIn = async (host, pwd) => {
          const response = await request(host, '/auth/login', '', 'POST', {
            username: user,
            password: pwd,
          });
          assert.equal(response.status, 201);
          return response.headers.getSetCookie()[0].split(';')[0];
        };
        const original = await signIn(issuer, password);
        const failedCount = () =>
          db
            .selectFrom('audit_logs')
            .select((eb) => eb.fn.countAll().as('n'))
            .where('action', '=', 'auth.login_failed')
            .executeTakeFirstOrThrow();
        const before = Number((await failedCount()).n);
        assert.equal(
          (
            await request(issuer, '/auth/login', '', 'POST', {
              username: user,
              password: password + 'wrong',
            })
          ).status,
          401,
        );
        assert.equal(Number((await failedCount()).n), before + 1);
        const extra = await signIn(issuer, password);
        assert.equal((await request(revoker, '/auth/logout', extra, 'POST')).status, 201);
        for (const host of [old, origin])
          assert.equal((await request(host, '/auth/me', extra)).status, 401);
        assert.equal(
          (
            await request(revoker, '/auth/change-password', original, 'POST', {
              currentPassword: password + 'wrong',
              newPassword: password + '2',
            })
          ).status,
          401,
        );
        const audit = await db
          .selectFrom('audit_logs')
          .select(['action', 'details_json'])
          .where('resource_id', '=', userId)
          .where('action', 'in', ['auth.logout', 'auth.change_password_failed'])
          .execute();
        assert.deepEqual(audit.map((row) => row.action).sort(), [
          'auth.change_password_failed',
          'auth.logout',
        ]);
        for (const row of audit) assert.deepEqual(JSON.parse(row.details_json), {});
        assert.equal(
          (
            await request(revoker, '/auth/change-password', original, 'POST', {
              currentPassword: password,
              newPassword: password + '2',
            })
          ).status,
          200,
        );
        for (const host of [old, origin])
          assert.equal((await request(host, '/auth/me', original)).status, 401);
        const current = await signIn(revoker, password + '2');
        let stream;
        if (process.env.GO_CONTROL_MODULES.split(',').includes('task-logs')) {
          const taskId = '10000000-0000-4000-8000-000000000003';
          await db
            .updateTable('tasks')
            .set({ status: 'RUNNING' })
            .where('id', '=', taskId)
            .execute();
          const response = await fetch(
            origin + '/api/v1/tasks/' + taskId + '/logs/stream?offset=100000',
            {
              headers: { cookie: current },
              signal: AbortSignal.timeout(8000),
            },
          );
          assert.equal(response.status, 200);
          stream = response.body.getReader();
          assert.equal((await stream.read()).done, false);
        }
        assert.equal(
          (await request(issuer, '/users/' + userId, admin, 'PATCH', { status: 'DISABLED' }))
            .status,
          200,
        );
        if (stream) {
          while (!(await stream.read()).done) {}
          await db
            .updateTable('tasks')
            .set({ status: 'SUCCESS' })
            .where('id', '=', '10000000-0000-4000-8000-000000000003')
            .execute();
        }
        for (const host of [old, origin])
          assert.equal((await request(host, '/auth/me', current)).status, 401);
      }
    }
    await compare('/health');
    await compare('/portal', '', 401);
    await compare('/search?q=Phase', 'veyops_session=' + '0'.repeat(64), 401);
    await compare('/search?unexpected=true', admin, 400);
    assert.ok((await request(origin, '/service-portal/favorites/' + serviceId, admin, 'PUT')).ok);
    const operatorPw = 'operator-fixture-password';
    assert.ok(
      (
        await request(origin, '/users', admin, 'POST', {
          username: 'wave-operator',
          password: operatorPw,
          role: 'OPERATOR',
        })
      ).ok,
    );
    for (const [user, pw] of [
      ['baseline-reader', 'initial-test-reader-password'],
      ['wave-operator', operatorPw],
      ['root', process.env.ADMIN_PASSWORD],
    ]) {
      let cookie = admin;
      if (user !== 'root') {
        cookie = await login(user, pw);
        await compare('/service-portal', cookie, 403);
        const updated = pw + '-updated';
        assert.ok(
          (
            await request(origin, '/auth/change-password', cookie, 'POST', {
              currentPassword: pw,
              newPassword: updated,
            })
          ).ok,
        );
        cookie = await login(user, updated);
      }
      for (const route of [
        '/project-catalog',
        '/portal?page=999&pageSize=1',
        '/portal?tag=50%25',
        '/portal?q=new.example',
        '/portal?q=no-match',
        '/portal?q=zz&page=99&pageSize=4',
        '/search?q=bulk',
        '/search?q=registry.example',
        '/project-catalog?abnormal=true',
        '/project-catalog?serviceId=' + serviceId,
        '/service-portal',
        '/service-portal?tag=50%25',
        '/service-portal?projectId=' + project,
        '/service-portal/options?kind=tags',
        '/service-portal/options?kind=projects&q=Phase',
        '/search?q=Phase',
        '/search?q=%25',
        '/search?q=Baseline',
        '/search',
        '/search?kind=DOCKER_IMAGE&q=image',
        '/search?kind=ARTIFACT_VERSION&q=file',
      ]) {
        await compare(route, cookie);
      }
      const favorites = await compare('/service-portal?favorites=true', cookie);
      assert.equal(favorites.total, user === 'root' ? 1 : 0);
    }
    const { chromium } = require(process.env.VEYOPS_PLAYWRIGHT_MODULE || 'playwright-core');
    const browser = await chromium.launch(
      process.env.VEYOPS_CHROMIUM_EXECUTABLE
        ? { executablePath: process.env.VEYOPS_CHROMIUM_EXECUTABLE }
        : { channel: 'chrome' },
    );
    try {
      for (const host of [old, origin]) {
        const context = await browser.newContext();
        await context.addCookies([
          { name: 'veyops_session', value: admin.split('=')[1], url: host },
        ]);
        const page = await context.newPage();
        await page.goto(host + '/#/overview');
        const link = page.locator('a[href="https://new.example.test/app"]').first();
        await link.waitFor({ state: 'attached' });
        await page.goto(host + '/#/projects');
        await page.getByRole('link', { name: 'Phase Zero Project', exact: true }).first().waitFor();
        await context.close();
      }
    } finally {
      await browser.close();
    }
    child.kill('SIGTERM');
    const [code, signal] = await exit;
    // Node terminates the process directly on Windows. Unix delivers SIGTERM to the Go handler.
    if (process.platform === 'win32') assert.equal(signal, 'SIGTERM');
    else assert.equal(code, 0);
    child = null;
    const probe = createServer().listen(n, '127.0.0.1');
    await once(probe, 'listening');
    await new Promise((r) => probe.close(r));
    console.log(
      driver +
        ': TS/Go responses, three roles, favorites, React navigation and port release passed',
    );
  } finally {
    if (child && child.exitCode === null) {
      child.kill();
      await exit;
    }
    if (app) await app.close();
    await fs.rm(dir, { recursive: true, force: true });
  }
}
async function main() {
  const dialect = process.argv[2];
  if (dialect === 'sqlite') return check('sqlite');
  if (dialect === 'postgres-isolated') return check('postgres', process.env.VEYOPS_ISOLATED_URL);
  if (dialect !== 'postgres' || !process.env.VEYOPS_TEST_POSTGRES_URL)
    throw Error('pass sqlite or postgres with VEYOPS_TEST_POSTGRES_URL');
  const { withIsolatedPostgres } = require('../../apps/api/dist/tests/helpers/isolated-postgres');
  // The fixture producer and both runtimes must read DATA_DIR before importing the TS application.
  await withIsolatedPostgres(process.env.VEYOPS_TEST_POSTGRES_URL, async (url) => {
    execFileSync(process.execPath, [__filename, 'postgres-isolated'], {
      env: { ...process.env, VEYOPS_ISOLATED_URL: url },
      stdio: 'inherit',
    });
  });
}
main().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
