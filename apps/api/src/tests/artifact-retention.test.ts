import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { mkdir, readFile, rm, rmdir, writeFile } from 'node:fs/promises';
import { basename, join } from 'node:path';
import test, { type TestContext } from 'node:test';
import { dataDirectory } from '../core/config';
import { DatabaseService } from '../core/database/database.service';
import { lockAvailableArtifacts } from '../modules/artifacts/artifact-availability';
import { protectedArtifacts } from '../modules/artifacts/artifact-cleanup-protection';
import { ArtifactRetentionService } from '../modules/artifacts/artifact-retention.service';
import { ArtifactsService } from '../modules/artifacts/artifacts.service';
import { AuditService } from '../modules/audit/audit.service';
import {
  deploymentScopeKey,
  normalizeReleasePath,
  type ReleaseScope,
} from '../modules/deployments/deployment-scope';
import { DeploymentsService } from '../modules/deployments/deployments.service';
import {
  createPostgresTestDatabase,
  postgresTestUrl,
  withIsolatedPostgres,
} from './helpers/isolated-postgres';
import { withCleanupPreview, type PreviewComparison } from './helpers/cleanup-preview';

const gateway = process.env.VEYOPS_TEST_CLEANUP_PREVIEW_GATEWAY;

const now = Date.now();
const yesterday = now - 86_400_000;
const expired = now - 31 * 86_400_000;

async function sqlite(t: TestContext) {
  const previousClient = process.env.DATABASE_CLIENT;
  const previousPath = process.env.DATABASE_PATH;
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = ':memory:';
  let database: DatabaseService;
  try {
    database = new DatabaseService();
  } finally {
    if (previousClient === undefined) delete process.env.DATABASE_CLIENT;
    else process.env.DATABASE_CLIENT = previousClient;
    if (previousPath === undefined) delete process.env.DATABASE_PATH;
    else process.env.DATABASE_PATH = previousPath;
  }
  t.after(() => database.onApplicationShutdown());
  await database.onModuleInit();
  return database;
}

async function verifyRetention(
  t: TestContext,
  database: DatabaseService,
  compare?: PreviewComparison,
) {
  const db = database.db;
  const audit = new AuditService(database);
  const retention = new ArtifactRetentionService(database, audit);
  const ids = Object.fromEntries(
    ['user', 'project', 'service', 'env', 'target', 'server', 'pipeline', 'version'].map((key) => [
      key,
      randomUUID(),
    ]),
  ) as Record<
    'user' | 'project' | 'service' | 'env' | 'target' | 'server' | 'pipeline' | 'version',
    string
  >;
  const time = { created_at: now, updated_at: now };
  await db
    .insertInto('users')
    .values({
      id: ids.user,
      username: 'retention',
      password_hash: 'test',
      role: 'ADMIN',
      ...time,
    })
    .execute();
  await db
    .insertInto('projects')
    .values({
      id: ids.project,
      name: 'retention',
      slug: 'retention',
      created_by: ids.user,
      ...time,
    })
    .execute();
  await db
    .insertInto('services')
    .values({
      id: ids.service,
      project_id: ids.project,
      name: 'release',
      slug: 'release',
      ...time,
    })
    .execute();
  await db
    .insertInto('environments')
    .values({
      id: ids.env,
      project_id: ids.project,
      name: 'test',
      slug: 'test',
      ...time,
    })
    .execute();
  await db
    .insertInto('deployment_targets')
    .values({ id: ids.target, name: 'test', ...time })
    .execute();
  await db
    .insertInto('servers')
    .values({ id: ids.server, name: 'test', host: '127.0.0.1', username: 'ops', ...time })
    .execute();
  await db
    .insertInto('pipelines')
    .values({
      id: ids.pipeline,
      project_id: ids.project,
      service_id: ids.service,
      name: 'release',
      ...time,
    })
    .execute();
  await db
    .insertInto('pipeline_versions')
    .values({
      id: ids.version,
      pipeline_id: ids.pipeline,
      version: 1,
      definition_json: '{}',
      created_by: ids.user,
      created_at: now,
    })
    .execute();
  async function task(status: string, payload = {}) {
    const id = randomUUID();
    await db
      .insertInto('tasks')
      .values({
        id,
        task_type: 'PIPELINE',
        status,
        name: 'release',
        created_by: ids.user,
        payload_json: JSON.stringify(payload),
        ...time,
      })
      .execute();
    return id;
  }
  async function run(createdAt: number) {
    const taskId = await task('SUCCESS');
    const runId = randomUUID();
    const sha = 'a'.repeat(40);
    await db
      .insertInto('pipeline_runs')
      .values({
        id: runId,
        task_id: taskId,
        pipeline_id: ids.pipeline,
        pipeline_version_id: ids.version,
        project_id: ids.project,
        service_id: ids.service,
        environment_id: ids.env,
        target_id: ids.target,
        git_ref: sha,
        commit_sha: sha,
        build_location_snapshot: 'MANAGER',
        artifact_type_snapshot: 'FILE',
        created_at: createdAt,
      })
      .execute();
    return { runId, taskId };
  }
  const root = join(dataDirectory, 'artifacts');
  await mkdir(root, { recursive: true });
  async function archive(runId: string, createdAt: number, alias?: string) {
    const id = randomUUID();
    const file = alias ?? join(root, `${id}.tar.gz`);
    if (!alias) {
      t.after(() => rm(file, { force: true }));
      await writeFile(file, 'test data');
    }
    await db
      .insertInto('artifacts')
      .values({
        id,
        project_id: ids.project,
        service_id: ids.service,
        pipeline_run_id: runId,
        artifact_type: 'FILE',
        storage_type: 'LOCAL_FILE',
        storage_key: file,
        created_at: createdAt,
        size_bytes: 9,
      })
      .execute();
    return { id, file };
  }

  const currentRun = await run(expired);
  const current = await archive(currentRun.runId, expired);
  const targetId = randomUUID();
  await db
    .insertInto('task_targets')
    .values({
      id: targetId,
      task_id: currentRun.taskId,
      server_id: ids.server,
      server_name_snapshot: 'test',
      host_snapshot: '127.0.0.1',
    })
    .execute();
  await db
    .insertInto('deployment_records')
    .values({
      id: randomUUID(),
      pipeline_run_id: currentRun.runId,
      artifact_id: current.id,
      task_target_id: targetId,
      service_id: ids.service,
      environment_id: ids.env,
      server_id: ids.server,
      status: 'SUCCESS',
      health_status: 'HEALTHY',
      started_at: expired,
    })
    .execute();
  const immutableRun = await run(expired);
  const pending = await archive(immutableRun.runId, expired);
  await task('PENDING', { pipeline: { deploymentArtifacts: [{ id: pending.id }] } });
  const alias = await archive(immutableRun.runId, expired, current.file);
  const oldRun = await run(expired);
  const old = await archive(oldRun.runId, expired);
  const yesterdayRun = await run(yesterday);
  const exceeded = await archive(yesterdayRun.runId, yesterday);
  const newRun = await run(now);
  const recent = await archive(newRun.runId, now);
  const recentSibling = await archive(newRun.runId, now);

  const scope = { serviceId: ids.service, environmentId: ids.env };
  assert.deepEqual(await retention.settings(scope), {
    maxBuilds: 20,
    maxDays: 30,
    inherited: true,
  });
  assert.deepEqual(
    (await retention.preview(now)).candidates.flatMap((entry) => entry.artifactIds),
    [old.id],
  );
  await retention.configure({ maxBuilds: 1, maxDays: 365 }, ids.user, scope);
  const candidates = new Set(
    (await retention.preview(now)).candidates.flatMap((entry) => entry.artifactIds),
  );
  assert.deepEqual(candidates, new Set([old.id, exceeded.id]));

  // Pin and deployment references committed after preview must be re-read before deletion.
  await retention.pin(old.id, true, ids.user);
  const result = await retention.prune([old.id, exceeded.id, pending.id, alias.id], ids.user, now);
  assert.deepEqual(result, {
    pruned: [exceeded.id],
    failed: [],
    skipped: [old.id, pending.id, alias.id],
  });
  assert.equal(await readFile(old.file, 'utf8'), 'test data');
  await assert.rejects(readFile(exceeded.file), /ENOENT/);
  for (const item of [current, pending, recent, recentSibling])
    assert.equal(await readFile(item.file, 'utf8'), 'test data');
  await assert.rejects(
    db.transaction().execute((tx) => lockAvailableArtifacts(tx, [exceeded.id])),
    /归档已清理/,
  );
  const artifacts = new ArtifactsService(database);
  const pruned = (await artifacts.list(ids.project)).find((row) => row.id === exceeded.id);
  assert.equal(pruned?.prunedAt, now);
  assert.equal(pruned.downloadAvailable, false);
  await assert.rejects(artifacts.download(exceeded.id), /可下载的归档/);
  assert.equal(
    (await audit.list()).some((event) => event.action === 'artifact.retention.prune'),
    true,
  );
  assert.equal((await retention.configure(null, ids.user, scope)).inherited, true);

  const registry = await archive(oldRun.runId, expired);
  const registryDigest = `sha256:${'a'.repeat(64)}`;
  await db
    .updateTable('artifacts')
    .set({
      artifact_type: 'DOCKER_IMAGE',
      storage_type: 'REGISTRY_IMAGE',
      storage_key: `registry.example.invalid/test/web@${registryDigest}`,
      archive_key: basename(registry.file),
      image_digest: registryDigest,
      compose_yaml: 'services: {}',
      compose_checksum: 'c'.repeat(64),
    })
    .where('id', '=', registry.id)
    .execute();
  assert.deepEqual((await retention.prune([registry.id], ids.user, now)).pruned, [registry.id]);
  await assert.rejects(readFile(registry.file), /ENOENT/);
  await db.transaction().execute((tx) => lockAvailableArtifacts(tx, [registry.id]));
  const registryRow = (await artifacts.list(ids.project)).find((row) => row.id === registry.id)!;
  assert.equal(registryRow.deployable, true);
  assert.equal(registryRow.downloadAvailable, false);
  assert.equal(registryRow.imageDigest, registryDigest);

  const delayed = await archive(oldRun.runId, expired);
  await rm(delayed.file);
  await mkdir(delayed.file);
  try {
    assert.deepEqual(await retention.prune([delayed.id], ids.user, now), {
      pruned: [],
      failed: [delayed.id],
      skipped: [],
    });
  } finally {
    await rmdir(delayed.file);
  }
  await writeFile(delayed.file, 'test data');
  await retention.pruneExpired();
  await assert.rejects(readFile(delayed.file), /ENOENT/);
  const removed = await db
    .selectFrom('artifacts')
    .select('archive_deleted_at')
    .where('id', '=', delayed.id)
    .executeTakeFirstOrThrow();
  assert.ok(removed.archive_deleted_at);

  const fileScope = (deployPath: string): ReleaseScope => ({
    projectId: ids.project,
    serviceId: ids.service,
    environmentId: ids.env,
    definition: { artifactType: 'FILE', deployPath },
    graphDeployment: { method: 'FILE' },
  });
  async function deployed(
    scope: ReleaseScope,
    startedAt: number,
    activatedAt: number,
    health: string,
  ) {
    const artifact = await archive(currentRun.runId, expired);
    const id = randomUUID();
    await db
      .insertInto('deployment_records')
      .values({
        id,
        pipeline_run_id: currentRun.runId,
        artifact_id: artifact.id,
        task_target_id: targetId,
        service_id: ids.service,
        environment_id: ids.env,
        server_id: ids.server,
        status: 'SUCCESS',
        health_status: health,
        deploy_path: scope.definition.deployPath,
        release_path_key: normalizeReleasePath(scope.definition.deployPath),
        release_scope_key: deploymentScopeKey(scope, ids.server),
        started_at: startedAt,
        activated_at: activatedAt,
      })
      .execute();
    return { id, artifactId: artifact.id };
  }
  const one = fileScope('/srv/veyops/location-one');
  const two = fileScope('/srv/veyops/location-two');
  const oldHealthy = await deployed(one, now - 40, now - 30, 'HEALTHY');
  const currentOne = await deployed(
    fileScope('/srv/veyops/./location-one/'),
    now - 29,
    now - 5,
    'UNKNOWN',
  );
  const superseded = await deployed(one, now - 20, now - 10, 'NOT_CHECKED');
  const currentTwo = await deployed(two, now - 15, now - 2, 'HEALTHY');
  const repositories = new DeploymentsService(database);
  assert.equal((await repositories.currentSnapshot(db, one, ids.server))?.id, currentOne.id);
  assert.equal((await repositories.currentSnapshot(db, two, ids.server))?.id, currentTwo.id);
  await assert.rejects(
    repositories.assertGraphReleasePath(
      db,
      {
        ...one,
        definition: { ...one.definition, artifactType: 'DOCKER_IMAGE' },
        graphDeployment: { method: 'COMPOSE' },
      },
      ids.server,
    ),
    /部署目录已有其他发布/,
  );
  const protectedIds = await protectedArtifacts(db);
  for (const { artifactId } of [oldHealthy, currentOne, currentTwo])
    assert.ok(protectedIds.has(artifactId));
  assert.ok(!protectedIds.has(superseded.artifactId));
  if (compare) {
    await compare(ids, [
      current.id,
      alias.id,
      pending.id,
      old.id,
      exceeded.id,
      recent.id,
      registry.id,
      oldHealthy.artifactId,
      currentOne.artifactId,
      superseded.artifactId,
      currentTwo.artifactId,
    ]);
  }
}

test('artifact retention protects current, pending and pinned archives on SQLite', async (t) => {
  if (gateway) return withCleanupPreview(t, gateway, verifyRetention);
  await verifyRetention(t, await sqlite(t));
});

test(
  'artifact retention protects current, pending and pinned archives on PostgreSQL',
  { skip: !postgresTestUrl },
  async (t) => {
    if (gateway)
      return withIsolatedPostgres(postgresTestUrl!, (url) =>
        withCleanupPreview(t, gateway, verifyRetention, url),
      );
    await verifyRetention(t, await createPostgresTestDatabase(t));
  },
);
