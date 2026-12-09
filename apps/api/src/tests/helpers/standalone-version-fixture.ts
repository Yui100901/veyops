import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import { loadStandaloneEvidence } from '../../modules/deployments/standalone-version-evidence';

export async function checkStandaloneVersion(
  db: Kysely<Database>,
  fixture: {
    recordId: string;
    projectId: string;
    serviceId: string;
    environmentId: string;
    serverId: string;
    userId: string;
  },
) {
  const { recordId, projectId, serviceId, serverId } = fixture;
  const id = randomUUID(),
    location = randomUUID(),
    monitor = randomUUID(),
    now = Date.now();
  const imageId = 'sha256:' + 'a'.repeat(64);
  const physical = {
    kind: 'DOCKER_IMAGE',
    location: 'DOCKER_ENGINE',
    engineId: 'real-engine',
    serverId,
    hostKeyFingerprint: 'a'.repeat(64),
    imageId,
    platform: 'linux/amd64',
  };
  await db
    .insertInto('artifacts')
    .values({
      id,
      project_id: projectId,
      service_id: serviceId,
      server_id: serverId,
      artifact_type: 'DOCKER_IMAGE',
      storage_type: 'REMOTE_IMAGE',
      storage_key: 'image:latest',
      created_at: now,
      physical_json: JSON.stringify(physical),
    })
    .execute();
  const release = await db
    .updateTable('deployment_records')
    .where('id', '=', recordId)
    .set({ artifact_id: id, release_snapshot_json: null })
    .returning('pipeline_run_id')
    .executeTakeFirstOrThrow();
  await db
    .updateTable('pipeline_runs')
    .where('id', '=', release.pipeline_run_id)
    .set({ artifact_type_snapshot: 'DOCKER_IMAGE' })
    .execute();
  await db
    .insertInto('service_monitors')
    .values({
      id: monitor,
      service_id: serviceId,
      project_id: projectId,
      name: 'Version fixture',
      runtime_name: null,
      revision: 1,
    })
    .execute();
  await db
    .insertInto('service_log_sources')
    .values({
      id: location,
      monitor_id: monitor,
      server_id: serverId,
      project_id: projectId,
      service_id: serviceId,
      type: 'DOCKER',
      enabled: 0,
      monitor_enabled: 1,
      alerts_enabled: 0,
      removed_at: null,
      selector_json: JSON.stringify({ kind: 'CONTAINER_NAME', name: 'orders.api' }),
      read_from: now,
      next_at: now,
      lease: null,
      lease_until: 0,
      attempted_at: null,
      succeeded_at: null,
      error: null,
    })
    .execute();
  const lookup = async () =>
    (await loadStandaloneEvidence(db, projectId, serviceId, [recordId])).get(recordId);
  assert.equal((await lookup())?.imageId, imageId);
  // A historical Compose deployment cannot be reduced to a single monitored replica,
  // even if the Compose snapshot is now incomplete.
  await db
    .updateTable('deployment_records')
    .set({ compose_release_json: '{}' })
    .where('id', '=', recordId)
    .execute();
  assert.equal(await lookup(), undefined);
  await db
    .updateTable('deployment_records')
    .set({ compose_release_json: null })
    .where('id', '=', recordId)
    .execute();
  await db
    .updateTable('artifacts')
    .set({ physical_json: JSON.stringify({ ...physical, serverId: randomUUID() }) })
    .where('id', '=', id)
    .execute();
  assert.equal(await lookup(), undefined);
  await db
    .updateTable('artifacts')
    .set({ physical_json: JSON.stringify(physical) })
    .where('id', '=', id)
    .execute();
  await db
    .updateTable('service_log_sources')
    .set({ selector_json: JSON.stringify({ kind: 'RUNTIME_NAME' }) })
    .where('id', '=', location)
    .execute();
  assert.equal(await lookup(), undefined);
}
