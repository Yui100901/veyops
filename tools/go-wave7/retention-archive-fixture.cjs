const { createHash, randomUUID } = require('node:crypto');

// Add an expired archive on the frozen schema. Its pipeline marker and service
// are isolated from the graph fixture, so the expected preview is unambiguous.
async function seedRetentionArchive(env, retiredKey, bytes) {
  const fromSnapshot = env.VEYOPS_FROZEN_ROOT
    ? require('node:module').createRequire(
        require('node:path').resolve(env.VEYOPS_FROZEN_ROOT, 'package.json'),
      )
    : require;
  const { Kysely, SqliteDialect, PostgresDialect } = fromSnapshot('kysely');
  const dialect =
    env.DATABASE_CLIENT === 'sqlite'
      ? new SqliteDialect({ database: fromSnapshot('better-sqlite3')(env.DATABASE_PATH) })
      : new PostgresDialect({
          pool: new (fromSnapshot('pg').Pool)({ connectionString: env.DATABASE_URL }),
        });
  const db = new Kysely({ dialect });
  const archiveId = randomUUID();
  try {
    await db.transaction().execute(async (tx) => {
      const project = await tx
        .selectFrom('projects')
        .select(['id', 'created_by'])
        .where('slug', '=', 'phase-zero')
        .executeTakeFirstOrThrow();
      const service = await tx
        .selectFrom('services')
        .select('id')
        .where('project_id', '=', project.id)
        .where('slug', '=', 'baseline')
        .executeTakeFirstOrThrow();
      const scope = { project_id: project.id, service_id: service.id };
      const actor = { created_by: project.created_by };
      const time = { created_at: 1, updated_at: 1 };
      const pipeline = randomUUID(),
        version = randomUUID(),
        environment = randomUUID();
      const task = randomUUID(),
        run = randomUUID();
      await tx
        .insertInto('environments')
        .values({
          id: environment,
          project_id: project.id,
          name: 'Retention',
          slug: 'retention',
          ...time,
        })
        .execute();
      await tx
        .insertInto('pipelines')
        .values({ id: pipeline, name: 'Archive', ...scope, ...time })
        .execute();
      await tx
        .insertInto('pipeline_versions')
        .values({
          id: version,
          pipeline_id: pipeline,
          version: 1,
          definition_json: '{}',
          ...actor,
          created_at: 1,
        })
        .execute();
      await tx
        .insertInto('tasks')
        .values({
          id: task,
          task_type: 'PIPELINE',
          status: 'SUCCESS',
          payload_json: '{}',
          ...actor,
          ...time,
        })
        .execute();
      await tx
        .insertInto('pipeline_runs')
        .values({
          id: run,
          pipeline_id: pipeline,
          pipeline_version_id: version,
          environment_id: environment,
          task_id: task,
          git_ref: 'main',
          commit_sha: 'a'.repeat(40),
          build_location_snapshot: 'MANAGER',
          artifact_type_snapshot: 'FILE',
          created_at: 1,
          ...scope,
        })
        .execute();
      await tx
        .insertInto('artifacts')
        .values({
          id: archiveId,
          pipeline_run_id: run,
          artifact_type: 'FILE',
          storage_type: 'LOCAL_FILE',
          storage_key: archiveId + '.tar.gz',
          created_at: 1,
          size_bytes: 7,
          ...scope,
        })
        .execute();
      await tx
        .insertInto('artifacts')
        .values({
          id: randomUUID(),
          pipeline_run_id: run,
          artifact_type: 'FILE',
          storage_type: 'LOCAL_FILE',
          storage_key: retiredKey,
          checksum: createHash('sha256').update(bytes).digest('hex'),
          size_bytes: bytes.length,
          created_at: 1,
          pruned_at: 2,
          ...scope,
        })
        .execute();
    });
  } finally {
    await db.destroy();
  }
  return { total: 1, candidates: [{ artifactIds: [archiveId], createdAt: 1, sizeBytes: 7 }] };
}

module.exports = { seedRetentionArchive };
