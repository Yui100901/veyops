import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import type { TestContext } from 'node:test';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import { DatabaseService } from '../../core/database/database.service';
import {
  ArtifactCleanupService,
  type ArtifactCleanupRef,
} from '../../modules/artifacts/artifact-cleanup.service';
import {
  physicalKey,
  type ArtifactPhysical,
} from '../../modules/artifacts/artifact-physical.service';
import { testGateway } from './graph-gateway';

type Scope = { user: string; project: string; service: string; server: string };
type Preview = Awaited<ReturnType<ArtifactCleanupService['preview']>>;
export type PreviewComparison = (ids: Scope, archives: string[]) => Promise<void>;
const previewPath = '/api/v1/artifact-retention/preview';

export async function withCleanupPreview(
  t: TestContext,
  binary: string,
  fixture: (t: TestContext, db: DatabaseService, compare: PreviewComparison) => Promise<void>,
  databaseUrl?: string,
) {
  const dir = await mkdtemp(join(tmpdir(), 'veyops-preview-'));
  const settings = {
    DATABASE_CLIENT: databaseUrl ? 'postgres' : 'sqlite',
    DATABASE_URL: databaseUrl ?? '',
    DATABASE_PATH: join(dir, 'state.db'),
    DATA_DIR: dir,
    ADMIN_PASSWORD: randomUUID(),
    ENCRYPTION_KEY: randomBytes(32).toString('hex'),
    COOKIE_SECURE: 'false',
    WORKER_ENABLED: 'false',
  };
  const previous = Object.fromEntries(Object.keys(settings).map((k) => [k, process.env[k]]));
  Object.assign(process.env, settings);
  try {
    const { AppModule } = await import('../../app.module.js');
    const { configureApp } = await import('../../bootstrap.js');
    const module = await Test.createTestingModule({ imports: [AppModule] }).compile();
    const app = module.createNestApplication<NestExpressApplication>({ logger: false });
    try {
      configureApp(app);
      await app.init();
      const server = await testGateway(t, app, 'settings', binary);
      const db = app.get(DatabaseService);
      const login = await request(app.getHttpServer())
        .post('/api/v1/auth/login')
        .send({ username: 'root', password: settings.ADMIN_PASSWORD })
        .expect(201);
      const cookie = login.get('set-cookie')![0]!.split(';')[0]!;
      const calls = t.mock.method(app.get(ArtifactCleanupService), 'preview');
      async function compare(artifacts: ArtifactCleanupRef[]): Promise<Preview> {
        const send = (endpoint: typeof server) =>
          request(endpoint).post(previewPath).set('Cookie', cookie).send({ artifacts }).expect(201);
        const expected = await send(await app.getUrl());
        const before = calls.mock.callCount();
        const actual = await send(server);
        assert.equal(calls.mock.callCount(), before, 'Go forwarded the preview to Nest');
        assert.deepEqual(actual.body, expected.body);
        return actual.body.data;
      }
      await fixture(t, db, async (ids, archives) => {
        const result = await compare(archives.map((artifactId) => ({ artifactId })));
        assert.ok(result.instances.some((item) => item.reason === '实例已固定保留'));
        assert.ok(
          result.instances.some((item) => item.reason === '活动部署、回滚基线或执行任务引用了实例'),
        );
        await compareInstances(db, ids, compare, async (artifacts, planDigest, status) => {
          const response = await request(app.getHttpServer())
            .post('/api/v1/artifact-retention/prune')
            .set('Cookie', cookie)
            .send({ artifacts, planDigest, idempotencyKey: randomUUID() })
            .expect(status);
          if (status === 201) {
            assert.equal(response.body.data.status, 'PENDING');
            assert.equal(response.body.data.instances.length, 2);
          }
        });
        const body = { artifacts: [{ artifactId: archives[0] }] };
        await request(server).post(previewPath).send(body).expect(401);
        await db.db
          .updateTable('users')
          .set({ role: 'OPERATOR' })
          .where('username', '=', 'root')
          .execute();
        await request(server).post(previewPath).set('Cookie', cookie).send(body).expect(403);
      });
    } finally {
      await app.close();
    }
  } finally {
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    // testGateway registers its exit hook first. SQLite stays locked until then on Windows.
    t.after(() => rm(dir, { recursive: true, force: true }));
  }
}

async function compareInstances(
  database: DatabaseService,
  ids: Scope,
  compare: (refs: ArtifactCleanupRef[]) => Promise<Preview>,
  confirm: (refs: ArtifactCleanupRef[], digest: string, status: number) => Promise<void>,
) {
  const db = database.db;
  const logical = randomUUID(),
    marker = randomUUID();
  const physical: ArtifactPhysical = {
    kind: 'DIRECTORY',
    location: 'SERVER_PATH',
    owner: 'MANAGED',
    serverId: ids.server,
    path: '/srv/releases/中文<&>\u2028a\u2029b',
    ownerToken: marker,
  };
  const base = {
    project_id: ids.project,
    service_id: ids.service,
    server_id: ids.server,
    artifact_type: 'DIRECTORY',
    storage_type: 'REMOTE_FILE',
    storage_key: physical.path!,
    physical_key: physicalKey(physical),
    physical_json: JSON.stringify(physical, null, 1),
    checksum: 'a'.repeat(64),
    created_at: Date.now(),
  };
  const first = randomUUID(),
    second = randomUUID(),
    external = randomUUID(),
    unkeyed = randomUUID();
  const unmanaged = { ...physical, owner: 'EXTERNAL' as const, path: '/srv/external' };
  await db
    .insertInto('artifacts')
    .values([
      { ...base, id: first, logical_artifact_id: logical },
      { ...base, id: second, logical_artifact_id: logical },
      {
        ...base,
        id: external,
        storage_key: unmanaged.path,
        physical_key: physicalKey(unmanaged),
        physical_json: JSON.stringify(unmanaged),
      },
      { ...base, id: unkeyed, physical_key: null },
    ])
    .execute();

  const one = { artifactId: logical, instanceId: first };
  const both = [{ artifactId: logical }];
  const shared = await compare([one]);
  assert.equal(shared.instances[0]?.action, 'DETACH');
  assert.equal(shared.instances[0]?.reason, '共享实物将保留');
  const full = await compare(both);
  assert.equal(full.eligibleCount, 2);
  assert.ok(
    full.instances.every((row) => row.action === 'REMOVE' && !Object.hasOwn(row, 'reason')),
  );
  assert.ok(!JSON.stringify(full).includes(marker));
  assert.deepEqual(await compare([{ artifactId: second }, one, one]), full);
  const others = await compare([{ artifactId: external }, { artifactId: unkeyed }]);
  assert.equal(
    others.instances.find((row) => row.instanceId === external)?.reason,
    '只解除外部引用',
  );
  assert.equal(
    others.instances.find((row) => row.instanceId === unkeyed)?.reason,
    '缺少可核对的实物身份',
  );

  await compareGraphProtection(database, ids, first, second, () => compare(both));
  assert.deepEqual(await compare(both), full);

  // The response omits ownership tokens. The digest must still bind the actual
  // stored receipt, including its private token, spacing and original key order.
  await db
    .updateTable('artifacts')
    .set({ physical_json: JSON.stringify({ ...physical, ownerToken: randomUUID() }) })
    .where('id', '=', first)
    .execute();
  const changed = await compare(both);
  assert.deepEqual(changed.instances, full.instances);
  assert.notEqual(changed.planDigest, full.planDigest);
  // Confirmation still belongs to Nest. With the worker disabled in this
  // isolated database, it only persists the approved plan for later processing.
  await confirm(both, full.planDigest, 409);
  assert.equal((await db.selectFrom('artifact_cleanup_jobs').select('id').execute()).length, 0);
  await confirm(both, changed.planDigest, 201);
  const busy = await compare(both);
  assert.equal(busy.eligibleCount, 0);
  assert.ok(
    busy.instances.every(
      (row) => row.reason === '实例已清理或正在处理' && row.status === 'CLEANING',
    ),
  );
  assert.equal((await db.selectFrom('artifact_cleanup_jobs').select('id').execute()).length, 1);
}

// Use separate instances to distinguish a trigger mapping from a static
// script binding. Disabling the trigger must release only the first instance.
async function compareGraphProtection(
  database: DatabaseService,
  ids: Scope,
  first: string,
  second: string,
  preview: () => Promise<Preview>,
) {
  const db = database.db;
  const graph = randomUUID(),
    trigger = randomUUID(),
    version = randomUUID();
  const now = Date.now();
  const definition = {
    flows: [
      {
        id: 'release',
        name: 'Release',
        model: 'FLOW_V2',
        nodes: [
          {
            id: 'release',
            type: 'START',
            name: 'Start',
            start: {
              artifacts: [
                { key: 'app', artifactDefinitionId: randomUUID(), source: 'RUN_PARAMETER' },
              ],
            },
          },
          { id: 'finish', type: 'END', name: 'End' },
        ],
        edges: [{ from: 'release', to: 'finish' }],
      },
      {
        id: 'verify',
        name: 'Verify',
        nodes: [
          { id: 'verify', type: 'START', name: 'Start' },
          { id: 'check', type: 'CHECK', name: 'Check', shell: { artifactPath: 'app' } },
          { id: 'done', type: 'END', name: 'End' },
        ],
        edges: [
          { from: 'verify', to: 'check' },
          { from: 'check', to: 'done' },
        ],
        inputBindings: { check: { artifact: { kind: 'VALUE', value: second } } },
      },
    ],
  };
  await db
    .insertInto('execution_graphs')
    .values({
      id: graph,
      project_id: ids.project,
      revision: 1,
      published_version: 1,
      draft_json: JSON.stringify(definition),
      created_at: now,
      updated_at: now,
    })
    .execute();
  await db
    .insertInto('execution_graph_versions')
    .values({
      id: version,
      graph_id: graph,
      version: 1,
      source_revision: 1,
      definition_json: JSON.stringify(definition),
      created_by: ids.user,
      created_at: now,
    })
    .execute();
  await db
    .insertInto('execution_graph_triggers')
    .values({
      id: trigger,
      project_id: ids.project,
      version: 1,
      flow_id: 'release',
      kind: 'API',
      name: 'Pinned artifact',
      enabled: 1,
      created_by: ids.user,
      created_at: now,
      updated_at: now,
      config_json: JSON.stringify({
        parameterMappings: { 'artifact:app': { source: 'VALUE', value: first } },
      }),
    })
    .execute();
  const blocked = await preview();
  assert.equal(blocked.eligibleCount, 0);
  assert.ok(blocked.instances.every((item) => item.reason === '已发布的图或在途运行引用了产物'));
  await db
    .updateTable('execution_graph_triggers')
    .set({ enabled: 0 })
    .where('id', '=', trigger)
    .execute();
  const partial = await preview();
  assert.equal(partial.eligibleCount, 1);
  assert.equal(
    partial.instances.find((item) => item.instanceId === first)?.reason,
    '共享实物将保留',
  );
  await db
    .updateTable('execution_graph_versions')
    .set({ retired_at: now })
    .where('id', '=', version)
    .execute();
}
