import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { resolve, join } from 'node:path';
import { tmpdir } from 'node:os';
import { mkdtemp, rm } from 'node:fs/promises';
import { startGoGateway } from './helpers/go-gateway';
import { createServer } from 'node:http';
import test from 'node:test';
import { Test } from '@nestjs/testing';
import type { NestExpressApplication } from '@nestjs/platform-express';
import request from 'supertest';
import { discover, SourceSyncError } from '../modules/git-sources/provider';
import { postgresTestUrl, withIsolatedPostgres } from './helpers/isolated-postgres';

const gitRow = (instance: string, id: number, path: string, priv = false) => ({
  id,
  name: path.split('/').at(-1),
  full_name: path,
  description: 'fixture',
  html_url: instance + '/' + path,
  clone_url: instance + '/' + path + '.git',
  private: priv,
  default_branch: id === 1 ? null : 'main',
  archived: id === 3,
});
test('GitHub combines visible private repositories with named public repositories and GitLab uses paginated namespace summaries', async () => {
  for (const provider of ['GITHUB', 'GITLAB'] as const) {
    const instance = provider === 'GITHUB' ? 'https://github.com' : 'https://git.example/sub';
    const seen: string[] = [];
    const rows = await discover(
      { provider, instance, account: 'team' },
      'readonly-fixture',
      async (input, options) => {
        const url = new URL(String(input)),
          page = Number(url.searchParams.get('page'));
        assert.equal(options?.redirect, 'error');
        seen.push(url.pathname);
        if (provider === 'GITHUB') {
          assert.equal(url.host, 'api.github.com');
          assert.equal(
            new Headers(options?.headers).get('authorization'),
            'Bearer readonly-fixture',
          );
          assert.ok(['/users/team/repos', '/user/repos'].includes(url.pathname));
          const items =
            url.pathname === '/user/repos'
              ? [gitRow(instance, 2, 'team/private', true), gitRow(instance, 3, 'other/app', true)]
              : [gitRow(instance, 1, 'team/public')];
          return Response.json(items.slice(page - 1, page));
        }
        if (url.pathname === '/sub/api/v4/projects') {
          assert.equal(url.searchParams.get('membership'), 'true');
          return Response.json([]);
        }
        assert.equal(url.pathname, '/sub/api/v4/users/team/projects');
        assert.equal(new Headers(options?.headers).get('private-token'), 'readonly-fixture');
        const row = gitRow(instance, page, 'team/' + (page === 1 ? 'public' : 'private'));
        return Response.json(
          page > 2
            ? []
            : [
                {
                  ...row,
                  path_with_namespace: row.full_name,
                  http_url_to_repo: row.clone_url,
                  web_url: row.html_url,
                  visibility: page === 1 ? 'public' : 'internal',
                  empty_repo: page === 1,
                },
              ],
        );
      },
    );
    assert.deepEqual(
      rows.map((x) => x.remote_id),
      ['1', '2'],
    );
    assert.equal(rows[0].default_branch, null);
    assert.notEqual(rows[1].visibility, 'public');
    assert.ok(seen.length >= 3);
  }
  await assert.rejects(
    discover(
      { provider: 'GITHUB', instance: 'https://github.com', account: 'team' },
      undefined,
      async () => Response.json([gitRow('https://github.com', 1, 'team/app')]),
    ),
    SourceSyncError,
  );
});

test('pagination does not publish a truncated or contradictory repository listing', async () => {
  const source = { provider: 'GITEA' as const, instance: 'https://git.example', account: 'team' };
  const responses = [
    Response.json([gitRow(source.instance, 1, 'team/a')], {
      headers: { link: '<next>; rel = next' },
    }),
    Response.json([gitRow(source.instance, 2, 'team/b')], {
      headers: { link: '<schema>; rel="describedby"' },
    }),
    Response.json([gitRow(source.instance, 3, 'team/c')], {
      headers: { link: '<first>; rel="first", <prev>; rel=prev' },
    }),
  ];
  const rows = await discover(source, undefined, async (url) => {
    assert.equal(new URL(String(url)).pathname, '/api/v1/users/team/repos');
    return responses.shift()!;
  });
  assert.deepEqual(
    rows.map((row) => row.remote_id),
    ['1', '2', '3'],
  );
  for (const headers of [
    new Headers({ link: '<next>; rel="next"' }),
    new Headers({ 'x-next-page': '2' }),
  ])
    await assert.rejects(
      discover(source, undefined, async () => Response.json([], { headers })),
      SourceSyncError,
    );
});

async function integration(url?: string) {
  const password = randomBytes(20).toString('hex'),
    token = randomBytes(20).toString('hex');
  const binary = process.env.VEYOPS_GIT_SOURCE_GO_BINARY;
  const dir = binary ? await mkdtemp(join(tmpdir(), 'veyops-git-parity-')) : undefined;
  let gateway: Awaited<ReturnType<typeof startGoGateway>> | undefined;
  Object.assign(process.env, {
    DATABASE_CLIENT: url ? 'postgres' : 'sqlite',
    DATABASE_PATH: dir ? join(dir, 'app.db') : ':memory:',
    WORKER_ENABLED: 'false',
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    ADMIN_PASSWORD: password,
    COOKIE_SECURE: 'false',
  });
  if (url) process.env.DATABASE_URL = url;
  let mode: 'ok' | 'partial' | 'denied' | 'empty' | 'rename' = 'ok',
    pages = 0,
    probes = 0;
  const host = createServer((req, res) => {
    const u = new URL(req.url!, 'http://localhost');
    if (binary && u.pathname.endsWith('/info/refs')) {
      probes++;
      const pkt = (v: string) => (4 + Buffer.byteLength(v)).toString(16).padStart(4, '0') + v;
      const sha = 'a'.repeat(40);
      res
        .writeHead(200, { 'content-type': 'application/x-git-upload-pack-advertisement' })
        .end(
          pkt('# service=git-upload-pack\n') +
            '0000' +
            pkt(sha + ' HEAD\0symref=HEAD:refs/heads/main\n') +
            pkt(sha + ' refs/heads/main\n') +
            pkt(sha + ' refs/tags/v1\n') +
            '0000',
        );
      return;
    }
    if (u.pathname !== '/sub/api/v1/user/repos') {
      res.writeHead(404).end();
      return;
    }
    pages++;
    if (mode === 'denied' || req.headers.authorization !== 'token ' + token) {
      res.writeHead(401).end();
      return;
    }
    const page = Number(u.searchParams.get('page'));
    if (mode === 'partial' && page === 2) {
      res.writeHead(503).end();
      return;
    }
    const rows =
      mode === 'empty'
        ? []
        : [
            gitRow(instance, 1, mode === 'rename' ? 'team/renamed' : 'team/app'),
            gitRow(instance, 2, 'other/app', true),
          ];
    res
      .writeHead(200, { 'Content-Type': 'application/json' })
      .end(JSON.stringify(rows.slice(page - 1, page)));
  });
  await new Promise<void>((ok) => host.listen(0, '127.0.0.1', ok));
  const address = host.address();
  assert.ok(address && typeof address !== 'string');
  const instance = 'http://127.0.0.1:' + address.port + '/sub';
  const { AppModule } = await import('../app.module.js');
  const { configureApp } = await import('../bootstrap.js');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { RepositoryMetadataService } =
    await import('../modules/projects/repository-metadata.service.js');
  const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
  module.get(RepositoryMetadataService).refreshBranches = async () => {
    probes++;
    return {
      status: 'CURRENT',
      syncedAt: Date.now(),
      checkedAt: Date.now(),
      error: null,
      branches: [],
      defaultBranch: null,
      tags: [],
    };
  };
  const app = module.createNestApplication<NestExpressApplication>({ logger: false });
  configureApp(app);
  const browserEnabled = (!url || !!binary) && !!process.env.VEYOPS_GIT_SOURCE_BROWSER,
    workspace = resolve(__dirname, '../../../..');
  if (browserEnabled) app.useStaticAssets(resolve(workspace, 'apps/web/dist'));
  try {
    await app.init();
    if (binary) {
      await app.listen(0, '127.0.0.1');
      gateway = await startGoGateway(binary, await app.getUrl(), workspace);
    }
    const target = gateway?.origin ?? app.getHttpServer();
    const base = '/api/v1',
      api = request.agent(target),
      operator = request.agent(target),
      viewer = request.agent(target);
    const db = app.get(DatabaseService).db;
    const root = await db
      .selectFrom('users')
      .select('password_hash')
      .where('username', '=', 'root')
      .executeTakeFirstOrThrow();
    for (const [username, role] of [
      ['operator', 'OPERATOR'],
      ['viewer', 'VIEWER'],
    ])
      await db
        .insertInto('users')
        .values({
          ...root,
          id: randomUUID(),
          username,
          role,
          created_at: Date.now(),
          updated_at: Date.now(),
        })
        .execute();
    for (const [agent, username] of [
      [api, 'root'],
      [operator, 'operator'],
      [viewer, 'viewer'],
    ] as const)
      await agent
        .post(base + '/auth/login')
        .send({ username, password })
        .expect(201);
    const credential = async (name: string) =>
      (
        await api
          .post(base + '/credentials')
          .send({ name, type: 'GIT_TOKEN', secret: { token } })
          .expect(201)
      ).body.data.id as string;
    const cred = await credential('discovery'),
      checkout = await credential('checkout');
    const sources = base + '/git-sources';
    const settings = {
      name: 'fixture git',
      provider: 'GITEA',
      instance,
      account: '',
      credentialId: cred,
      sharePrivate: false,
      enabled: true,
    };
    await operator.post(sources).send(settings).expect(403);
    const id = (await api.post(sources).send(settings).expect(201)).body.data.id;
    const project = async (slug: string) =>
      (
        await api
          .post(base + '/projects')
          .send({ slug, name: slug })
          .expect(201)
      ).body.data.id as string;
    const p = await project('catalog-one'),
      other = await project('catalog-two');
    const proj = base + '/projects/' + p,
      path = proj + '/git-sources/' + id + '/repositories',
      refresh = sources + '/' + id + '/refresh';
    await api.get(path).expect(409);
    await api.post(refresh).expect(201);
    assert.equal(pages, 3);
    assert.equal(probes, 0);
    assert.equal((await api.get(proj)).body.data.repositories.length, 0);
    assert.equal((await api.get(path)).body.data.items.length, 2);
    assert.equal((await operator.get(path)).body.data.items.length, 1);
    assert.equal((await api.get(path).query({ q: 'other/' })).body.data.items[0].remoteId, '2');
    assert.deepEqual(
      (await operator.get(path).query({ ids: '2,1' }).expect(200)).body.data.items.map(
        (row: { remoteId: string }) => row.remoteId,
      ),
      ['1'],
    );
    await api.get(path).query({ ids: '1,x' }).expect(400);
    await api
      .get(path)
      .query({ ids: Array(26).fill('1').join(',') })
      .expect(400);
    assert.equal(pages, 3);
    const join = (remoteId: string) => ({ selections: [{ remoteId }] });
    await viewer.get(path).expect(403);
    await viewer.post(path).send(join('1')).expect(403);
    await operator.post(path).send(join('2')).expect(409);
    await operator
      .post(path)
      .send({ ...join('1'), credentialId: checkout })
      .expect(403);
    const manual = {
      name: 'manual name',
      cloneUrl: instance + '/team/app',
      credentialId: checkout,
    };
    const manualId = (
      await api
        .post(proj + '/repositories')
        .send(manual)
        .expect(201)
    ).body.data.id;
    const imports = await Promise.all([
      api.post(path).send(join('1')).expect(201),
      api.post(path).send(join('1')).expect(201),
    ]);
    for (const response of imports) {
      assert.equal(response.body.data[0].id, manualId);
      assert.equal(response.body.data[0].credentialId, checkout);
      assert.equal(response.body.data[0].name, manual.name);
    }
    const otherPath = base + '/projects/' + other + '/git-sources/' + id + '/repositories';
    const second = (await api.post(otherPath).send(join('1')).expect(201)).body.data[0];
    assert.notEqual(second.id, manualId);
    assert.equal(second.credentialId, null);
    if (binary) {
      assert.equal(second.branchSyncStatus, 'CURRENT');
      assert.deepEqual(second.tagNames, ['v1']);
      assert.deepEqual(second.branchNames, ['main']);
    }
    await api
      .patch(sources + '/' + id)
      .send({ ...settings, sharePrivate: true })
      .expect(200);
    if (browserEnabled) {
      const browserProject = await project('browser-project');
      if (!gateway) await app.listen(0, '127.0.0.1');
      await promisify(execFile)(
        process.execPath,
        [resolve(workspace, 'tools/acceptance/git-sources-browser.cjs')],
        {
          timeout: 90000,
          env: {
            ...process.env,
            VEYOPS_GIT_SOURCE_FIXTURE: JSON.stringify({
              project: browserProject,
              password,
              origin: gateway?.origin ?? (await app.getUrl()),
              source: id,
              checkout,
            }),
          },
        },
      );
    }
    const concurrent = await Promise.all([
      operator.post(path).send(join('2')).expect(201),
      api
        .post(proj + '/repositories')
        .send({ name: 'private', cloneUrl: instance + '/other/app.git' })
        .expect(201),
    ]);
    assert.equal(concurrent[0].body.data[0].id, concurrent[1].body.data.id);
    assert.equal((await api.get(proj)).body.data.repositories.length, 2);
    assert.equal(
      (await api.get(path)).body.data.items.filter(
        (r: { projectRepositoryId?: string }) => r.projectRepositoryId,
      ).length,
      2,
    );
    const references = (await api.get(base + '/credentials/' + cred + '/usage').expect(200)).body
      .data;
    assert.match(JSON.stringify(references), /fixture git/);
    assert.ok(!JSON.stringify(references).includes(token));

    const legacy = await project('legacy-ambiguous');
    const projectRepo = await db
      .selectFrom('repositories')
      .selectAll()
      .where('id', '=', manualId)
      .executeTakeFirstOrThrow();
    const choices = [randomUUID(), randomUUID()];
    for (const repoId of choices)
      await db
        .insertInto('repositories')
        .values({
          ...projectRepo,
          id: repoId,
          project_id: legacy,
          git_source_id: null,
          git_instance: null,
          git_remote_id: null,
        })
        .execute();
    const ambiguous = base + '/projects/' + legacy + '/git-sources/' + id + '/repositories';
    const entry = (await api.get(ambiguous).expect(200)).body.data.items.find(
      (item: { remoteId: string }) => item.remoteId === '1',
    );
    assert.equal(entry.candidates.length, 2);
    const batch = [{ remoteId: '2' }, { remoteId: '1' }];
    await api.post(ambiguous).send({ selections: batch }).expect(409);
    const afterConflict = (await api.get(ambiguous).query({ ids: '2,1' }).expect(200)).body.data
      .items;
    assert.equal(
      afterConflict.find((r: { remoteId: string }) => r.remoteId === '2').projectRepositoryId,
      null,
    );
    assert.deepEqual(
      afterConflict
        .find((r: { remoteId: string }) => r.remoteId === '1')
        .candidates.map((c: { id: string }) => c.id)
        .sort(),
      [...choices].sort(),
    );
    const confirmed = { selections: [batch[0], { ...batch[1], existingRepositoryId: choices[1] }] };
    const imported = (await api.post(ambiguous).send(confirmed).expect(201)).body.data;
    assert.equal(imported[1].id, choices[1]);
    assert.equal(imported[1].credentialId, checkout);
    assert.notEqual(imported[0].id, imported[1].id);
    assert.deepEqual(
      (await api.post(ambiguous).send(confirmed).expect(201)).body.data.map(
        (r: { id: string }) => r.id,
      ),
      imported.map((r: { id: string }) => r.id),
    );
    mode = 'partial';
    await api.post(refresh).expect(409);
    await operator.get(path).expect(409);
    assert.equal((await db.selectFrom('git_source_repos').selectAll().execute()).length, 2);
    assert.equal((await api.get(sources)).body.data[0].state, 'PARTIAL');
    mode = 'denied';
    await api.post(refresh).expect(409);
    await operator.post(path).send(join('2')).expect(409);
    mode = 'rename';
    await api.post(refresh).expect(201);
    assert.equal((await api.post(path).send(join('1')).expect(201)).body.data[0].id, manualId);
    const renamed = (await api.get(proj)).body.data.repositories.find(
      (r: { id: string }) => r.id === manualId,
    );
    assert.equal(renamed.cloneUrl, manual.cloneUrl);
    assert.match(renamed.sourceNotice, /地址已变化/);
    mode = 'empty';
    await api.post(refresh).expect(201);
    assert.deepEqual((await api.get(path)).body.data.items, []);
    assert.match((await api.get(proj)).body.data.repositories[0].sourceNotice, /远端仓库/);
    mode = 'ok';
    await api.post(refresh).expect(201);
    await api
      .patch(base + '/credentials/' + cred)
      .send({ secret: { token: 'rotated-fixture' } })
      .expect(200);
    await api.get(path).expect(409);
    await api
      .patch(sources + '/' + id)
      .send({ ...settings, enabled: false })
      .expect(200);
    await api.get(path).expect(404);
    assert.equal((await api.get(proj)).body.data.repositories.length, 2);
  } finally {
    await gateway?.close();
    await app.close();
    if (dir) await rm(dir, { recursive: true, force: true });
    host.closeAllConnections();
    await new Promise<void>((done) => host.close(() => done()));
  }
}
test('SQLite Git discovery, role scope, atomic refresh and project-scoped imports', () =>
  integration());
test('PostgreSQL concurrent imports and Git source lifecycle', { skip: !postgresTestUrl }, () =>
  withIsolatedPostgres(postgresTestUrl!, integration),
);
