import 'reflect-metadata';
import assert from 'node:assert/strict';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdir, mkdtemp, readFile, rename, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';

test('directory deployment preflight reads the physical tree and cleaning a shared version only detaches its reference', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'veyops-directory-'));
  process.env.DATABASE_CLIENT = 'sqlite';
  process.env.DATABASE_PATH = ':memory:';
  process.env.DATA_DIR = root;
  process.env.ENCRYPTION_KEY = randomBytes(32).toString('hex');
  const { DatabaseService } = await import('../core/database/database.service.js');
  const { AuditService } = await import('../modules/audit/audit.service.js');
  const { ArtifactCleanupService } =
    await import('../modules/artifacts/artifact-cleanup.service.js');
  const { ArtifactPhysicalService, physicalKey } =
    await import('../modules/artifacts/artifact-physical.service.js');
  const { ArtifactsService } = await import('../modules/artifacts/artifacts.service.js');
  const db = new DatabaseService();
  await db.onModuleInit();
  t.after(async () => {
    await db.onApplicationShutdown();
    await rm(root, { recursive: true, force: true });
  });
  const physical = new ArtifactPhysicalService(null!, null!, null!, null!, null!);
  const audit = new AuditService(db);
  const artifacts = new ArtifactsService(db, physical, audit);
  const cleanup = new ArtifactCleanupService(db, audit, physical);
  const user = randomUUID(),
    project = randomUUID(),
    service = randomUUID(),
    now = Date.now();
  const times = { created_at: now, updated_at: now };
  await db.db
    .insertInto('users')
    .values({ id: user, username: 'fixture', password_hash: 'unused', ...times })
    .execute();
  await db.db
    .insertInto('projects')
    .values({ id: project, slug: 'orders', name: 'Orders', created_by: user, ...times })
    .execute();
  await db.db
    .insertInto('services')
    .values({ id: service, project_id: project, slug: 'web', name: 'Web', ...times })
    .execute();
  const workspace = join(root, 'checkout');
  await mkdir(join(workspace, 'output'), { recursive: true });
  await writeFile(join(workspace, 'output', 'index.html'), 'release');
  const receipt = await physical.collectBuilderPath({
    workspace,
    workingDirectory: '.',
    relativePath: '.',
    kind: 'DIRECTORY',
    collection: 'WORK_DIRECTORY',
    instanceId: randomUUID(),
  });
  const versions = [randomUUID(), randomUUID()];
  for (const id of versions)
    await db.db
      .insertInto('artifacts')
      .values({
        id,
        project_id: project,
        service_id: service,
        artifact_type: 'DIRECTORY',
        storage_type: 'BUILDER_PATH',
        storage_key: receipt.path!,
        physical_json: JSON.stringify(receipt),
        physical_key: physicalKey(receipt),
        artifact_name: 'site',
        created_at: now,
      })
      .execute();
  const [old, current] = versions as [string, string];
  const refs = [{ artifactId: old, instanceId: old }];
  const plan = await cleanup.preview(refs);
  assert.equal(plan.instances[0]?.action, 'DETACH');
  await cleanup.confirm(refs, plan.planDigest, randomUUID(), null);
  await cleanup.tick(new AbortController().signal);
  assert.equal((await artifacts.checkSelection(project, old, [])).status, 'MISSING');
  assert.equal((await artifacts.checkSelection(project, current, [])).status, 'AVAILABLE');
  assert.equal(await readFile(join(receipt.path!, 'output', 'index.html'), 'utf8'), 'release');
  await rename(receipt.path!, join(root, 'removed-by-operator'));
  assert.equal((await artifacts.checkSelection(project, current, [])).status, 'MISSING');
});
