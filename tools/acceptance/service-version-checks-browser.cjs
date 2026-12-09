// Build the API and Web first. Only the SSH transport and Docker output are fixtures.
const assert = require('node:assert/strict');
const { randomBytes, randomUUID } = require('node:crypto');
const { execFile } = require('node:child_process');
const { promisify } = require('node:util');
const { mkdtemp, mkdir, symlink, writeFile, rm } = require('node:fs/promises');
const { tmpdir } = require('node:os');
const { resolve, join } = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core');

async function run() {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-version-browser-'));
  const password = randomBytes(20).toString('hex');
  Object.assign(process.env, {
    DATABASE_CLIENT: 'sqlite',
    DATABASE_PATH: join(dir, 'app.db'),
    DATA_DIR: dir,
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
    ADMIN_PASSWORD: password,
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
  });
  require('reflect-metadata');
  const { Test } = require('@nestjs/testing');
  const { AppModule } = require('../../apps/api/dist/app.module');
  const { configureApp } = require('../../apps/api/dist/bootstrap');
  const { DatabaseService } = require('../../apps/api/dist/core/database/database.service');
  const { SshService } = require('../../apps/api/dist/infrastructure/ssh/ssh.service');
  const {
    deploymentScopeKey,
  } = require('../../apps/api/dist/modules/deployments/deployment-scope');
  const fileHost = randomUUID(),
    composeHost = randomUUID();
  const expected = 'sha256:' + '1'.repeat(64),
    changed = 'sha256:' + '2'.repeat(64);
  const calls = [];
  let fileOnline = true,
    mixed = false;
  const ssh = {
    async withDocker(target, _opts, run) {
      assert.equal(target.id, composeHost);
      calls.push(target.id);
      const ids = ['a'.repeat(64), 'b'.repeat(64)];
      let project;
      return run({
        json: async (path) => {
          if (path === '/info') return { ID: 'engine' };
          if (path.startsWith('/containers/json')) {
            project = JSON.parse(
              new URL('http://fixture' + path).searchParams.get('filters'),
            ).label[0].split('=')[1];
            return ids.map((Id) => ({ Id }));
          }
          if (path.startsWith('/containers/')) {
            const id = path.split('/')[2],
              index = ids.indexOf(id);
            assert.ok(index >= 0);
            return {
              Id: id,
              Name: '/orders-' + (index + 1),
              Image: index === 1 && mixed ? changed : expected,
              Config: {
                Image: 'orders:latest',
                Labels: {
                  'com.docker.compose.project': project,
                  'com.docker.compose.service': 'web',
                  'com.docker.compose.oneoff': 'False',
                },
              },
              State: { Running: true },
            };
          }
          const Id = decodeURIComponent(path.slice(8, -5));
          return { Id, Os: 'linux', Architecture: 'amd64' };
        },
      });
    },
    async execute(target, cmd) {
      calls.push(target.id);
      if (target.id === fileHost) {
        if (!fileOnline) throw new Error('fixture offline');
        assert(cmd.includes('VEYOPS_VERSION_FILE') && cmd.includes(dir));
        const { stdout } = await promisify(execFile)('sh', ['-c', cmd], { timeout: 2000 });
        return { exitCode: 0, stdout };
      }
      throw Error('unexpected shell operation');
    },
  };
  let app, browser;
  try {
    const module = await Test.createTestingModule({ imports: [AppModule] })
      .overrideProvider(SshService)
      .useValue(ssh)
      .compile();
    app = module.createNestApplication({ logger: false });
    configureApp(app);
    app.useStaticAssets(resolve(__dirname, '../../apps/web/dist'));
    await app.listen(0, '127.0.0.1');
    const baseURL = await app.getUrl();
    browser = await chromium.launch({
      executablePath: process.env.BROWSER_EXECUTABLE_PATH,
      channel: process.env.BROWSER_CHANNEL || 'chrome',
    });
    const admin = await browser.newContext({ baseURL });
    async function send(ctx, method, path, data) {
      const r = await ctx.request.fetch('/api/v1' + path, { method, data });
      assert.ok(r.ok(), method + ' ' + path + ' ' + r.status() + ' ' + (await r.text()));
      return (await r.json()).data;
    }
    async function login(ctx, username) {
      const updated = randomBytes(20).toString('hex');
      await send(ctx, 'POST', '/auth/login', { username, password });
      await send(ctx, 'POST', '/auth/change-password', {
        currentPassword: password,
        newPassword: updated,
      });
      await send(ctx, 'POST', '/auth/login', { username, password: updated });
    }
    await login(admin, 'root');
    const post = (path, data) => send(admin, 'POST', path, data);
    const project = await post('/projects', { name: '订单', slug: 'orders' });
    const p = project.id;
    const service = await post('/projects/' + p + '/services', {
      name: '订单 API',
      slug: 'orders-api',
    });
    const s = service.id;
    const env = randomUUID(),
      otherEnv = randomUUID(),
      version = randomUUID();
    const db = app.get(DatabaseService).db;
    const adminId = (
      await db
        .selectFrom('users')
        .select('id')
        .where('username', '=', 'root')
        .executeTakeFirstOrThrow()
    ).id;
    const cred = await post('/credentials', {
      name: 'fixture',
      type: 'SSH_PASSWORD',
      secret: { password: randomUUID() },
    });
    const now = Date.now(),
      times = { created_at: now, updated_at: now };
    await db
      .insertInto('environments')
      .values([
        { id: env, project_id: p, name: '生产环境', slug: 'prod', ...times },
        { id: otherEnv, project_id: p, name: '集成环境', slug: 'stage', ...times },
      ])
      .execute();
    await db
      .insertInto('servers')
      .values(
        [
          [fileHost, '文件主机'],
          [composeHost, '容器主机'],
        ].map(([id, name]) => ({
          id,
          name,
          host: 'fixture.invalid',
          username: 'fixture',
          credential_id: cred.id,
          host_key_fingerprint: 'SHA256:' + randomBytes(32).toString('base64').replace(/=+$/, ''),
          ...times,
        })),
      )
      .execute();
    const owner = [p, s, env].join(':'),
      fileRoot = join(dir, 'deployment');
    await mkdir(join(fileRoot, 'releases', version), { recursive: true });
    await writeFile(join(fileRoot, '.veyops-managed'), owner);
    await symlink('releases/' + version, join(fileRoot, 'current'));
    const pipeline = randomUUID(),
      pipelineVersion = randomUUID();
    await db
      .insertInto('pipelines')
      .values({ id: pipeline, project_id: p, service_id: s, name: '标准发布', ...times })
      .execute();
    await db
      .insertInto('pipeline_versions')
      .values({
        id: pipelineVersion,
        pipeline_id: pipeline,
        version: 1,
        definition_json: '{}',
        created_by: adminId,
        created_at: now,
      })
      .execute();
    let composeRecord;
    for (const server of [fileHost, composeHost]) {
      const file = server === fileHost;
      const task = randomUUID(),
        target = randomUUID(),
        run = randomUUID(),
        record = randomUUID();
      const snap = {
        projectId: p,
        serviceId: s,
        environmentId: env,
        releaseKey: version,
        definition: {
          artifactType: file ? 'FILE' : 'DOCKER_IMAGE',
          deployPath: file ? fileRoot : join(dir, 'compose'),
        },
      };
      const key = deploymentScopeKey(snap, server);
      await db
        .insertInto('tasks')
        .values({
          id: task,
          task_type: 'PIPELINE',
          created_by: adminId,
          project_id: p,
          service_id: s,
          environment_id: env,
          status: 'SUCCESS',
          payload_json: '{}',
          ...times,
        })
        .execute();
      await db
        .insertInto('task_targets')
        .values({
          id: target,
          task_id: task,
          server_id: server,
          server_name_snapshot: file ? '文件主机' : '容器主机',
          host_snapshot: 'fixture.invalid',
          status: 'SUCCESS',
          release_scope_key: key,
          started_at: now,
          finished_at: now,
        })
        .execute();
      await db
        .insertInto('pipeline_runs')
        .values({
          id: run,
          task_id: task,
          pipeline_id: pipeline,
          pipeline_version_id: pipelineVersion,
          project_id: p,
          service_id: s,
          environment_id: env,
          git_ref: 'main',
          commit_sha: 'a'.repeat(40),
          build_location_snapshot: 'TARGET',
          artifact_type_snapshot: snap.definition.artifactType,
          created_at: now,
        })
        .execute();
      await db
        .insertInto('deployment_records')
        .values({
          id: record,
          pipeline_run_id: run,
          task_target_id: target,
          service_id: s,
          environment_id: env,
          server_id: server,
          status: 'SUCCESS',
          release_version: file ? 'v1' : 'v2',
          release_scope_key: key,
          deploy_path: snap.definition.deployPath,
          release_snapshot_json: JSON.stringify(snap),
          compose_release_json: file
            ? null
            : JSON.stringify({
                composeProject: 'veyops-' + s.slice(0, 8) + '-' + env.slice(0, 8),
                dockerEngineId: 'engine',
                imageReference: 'orders:latest',
                imageId: expected,
                runtimeImages: [{ service: 'web', imageId: expected, platform: 'linux/amd64' }],
              }),
          activated_at: now,
          started_at: now,
          finished_at: now,
        })
        .execute();
      if (!file) composeRecord = record;
    }
    const page = await admin.newPage();
    page.setDefaultTimeout(8000);
    const route = '/#/projects/' + p + '/services?serviceId=' + s + '&environmentId=' + env;
    await page.goto(route);
    await page.getByRole('button', { name: '核对实机版本', exact: true }).click();
    const panel = page.getByRole('region', { name: '实机版本核对' });
    await panel.getByText('此环境还没有实机核对记录。').waitFor();
    assert.deepEqual(calls, []);
    await panel.getByRole('button', { name: '核对 2 台服务器' }).click();
    await panel.getByRole('button', { name: '一致 2', exact: true }).waitFor();
    const first = await panel.getByLabel('核对记录').inputValue();
    assert.equal(new Set(calls).size, 2);
    mixed = true;
    fileOnline = false;
    await panel.getByRole('button', { name: '核对 2 台服务器' }).click();
    await panel.getByRole('button', { name: '偏离 1' }).click();
    const host = panel.getByRole('article', { name: '容器主机' });
    await host.getByText('副本版本混合 · 查看 2 个副本').click();
    await host
      .locator('li')
      .filter({ hasText: 'orders-2' })
      .getByText(changed, { exact: true })
      .waitFor();
    assert(
      (await host.getByRole('link', { name: '来源发布' }).getAttribute('href')).includes(
        'recordId=' + composeRecord,
      ),
    );
    assert.equal(await panel.getByRole('article').count(), 1);
    await panel.getByRole('button', { name: '无法核对 1' }).click();
    const offline = panel.getByRole('article', { name: '文件主机' });
    await offline.getByText('上次有效观测', { exact: true }).waitFor();
    await offline.getByText('未取得观测值', { exact: true }).waitFor();
    await panel.getByLabel('核对记录').selectOption(first);
    await panel.getByRole('button', { name: '一致 2', exact: true }).waitFor();
    await panel.getByText(/选择部署目标/).click();
    await panel.getByRole('checkbox', { name: '文件主机' }).uncheck();
    const before = calls.length;
    await panel.getByRole('button', { name: '核对 1 台服务器' }).click();
    await panel.getByRole('button', { name: '全部 1', exact: true }).waitFor();
    assert.deepEqual(calls.slice(before), [composeHost]);
    await panel.getByLabel('部署环境').selectOption(otherEnv);
    await panel.getByText('此环境尚无部署目标。').waitFor();
    assert.equal(await panel.getByRole('article').count(), 0);
    await post('/users', { username: 'version-reader', role: 'VIEWER', password });
    const viewer = await browser.newContext({ baseURL });
    await login(viewer, 'version-reader');
    const read = await viewer.newPage();
    await read.goto(route);
    await read.getByRole('button', { name: '查看实机核对记录' }).click();
    await read.getByRole('button', { name: '偏离 1' }).waitFor();
    assert.equal(await read.getByRole('button', { name: /核对 \d+ 台服务器/ }).count(), 0);
    await read.getByRole('link', { name: '来源发布' }).click();
    await read.waitForURL((url) => url.hash.includes('recordId=' + composeRecord));
    console.log(
      'PASS service deployment UI: on-demand reads, independent versions, mixed Compose replicas, offline prior evidence, subset, report history, environment switch, viewer and source drill-down.',
    );
  } finally {
    await browser?.close();
    await app?.close();
    await rm(dir, { recursive: true, force: true });
  }
}
run().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
