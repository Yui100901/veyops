import type { Kysely } from 'kysely';
import type { Database } from '../../core/database/schema';
import type { ArtifactPhysical } from '../artifacts/artifact-physical.service';
import { dockerImageId } from './compose-version-evidence';

export interface StandaloneEvidence {
  name: string;
  imageId: string;
  platform: string | null;
  engine: string;
  serverId: string;
  fingerprint: string;
}

// A monitor belongs to a service and host, but has no environment or release key.
// Only use an explicitly selected container when that pairing has one release scope.
export async function loadStandaloneEvidence(
  db: Kysely<Database>,
  projectId: string,
  serviceId: string,
  recordIds: string[],
) {
  const matches = new Map<string, StandaloneEvidence>();
  if (!recordIds.length) return matches;
  const releases = await db
    .selectFrom('deployment_records as r')
    .innerJoin('pipeline_runs as run', 'run.id', 'r.pipeline_run_id')
    .innerJoin('artifacts as a', 'a.id', 'r.artifact_id')
    .select(['r.id', 'r.server_id', 'r.release_snapshot_json', 'a.physical_json'])
    .where('r.id', 'in', recordIds)
    .where('r.service_id', '=', serviceId)
    .where('r.compose_release_json', 'is', null)
    .where('run.project_id', '=', projectId)
    .where('run.artifact_type_snapshot', '=', 'DOCKER_IMAGE')
    .where('a.project_id', '=', projectId)
    .where('a.artifact_type', '=', 'DOCKER_IMAGE')
    .where('a.physical_json', 'is not', null)
    .where('r.server_id', 'is not', null)
    .execute();
  const hosts = [...new Set(releases.flatMap((r) => (r.server_id ? [r.server_id] : [])))];
  if (!hosts.length) return matches;
  const [scopes, locations] = await Promise.all([
    db
      .selectFrom('deployment_records')
      .select(['server_id', 'environment_id', 'release_scope_key'])
      .where('service_id', '=', serviceId)
      .where('server_id', 'in', hosts)
      .where((eb) => eb.or([eb('activated_at', 'is not', null), eb('status', '=', 'SUCCESS')]))
      .distinct()
      .execute(),
    db
      .selectFrom('service_log_sources')
      .select(['server_id', 'selector_json'])
      .where('project_id', '=', projectId)
      .where('service_id', '=', serviceId)
      .where('server_id', 'in', hosts)
      .where('removed_at', 'is', null)
      .where('type', '=', 'DOCKER')
      .execute(),
  ]);
  for (const release of releases) {
    const host = release.server_id;
    if (!host || scopes.filter((s) => s.server_id === host).length !== 1) continue;
    const sources = locations.filter((l) => l.server_id === host);
    if (sources.length !== 1) continue;
    try {
      // A declared Compose release must always be compared as a full project.
      if (JSON.parse(release.release_snapshot_json ?? 'null')?.graphDeployment) continue;
      const selector = JSON.parse(sources[0]!.selector_json);
      if (
        selector.kind !== 'CONTAINER_NAME' ||
        typeof selector.name !== 'string' ||
        !/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/.test(selector.name)
      )
        continue;
      const image = JSON.parse(release.physical_json!) as ArtifactPhysical;
      if (
        image.kind !== 'DOCKER_IMAGE' ||
        image.location !== 'DOCKER_ENGINE' ||
        image.serverId !== host ||
        !image.engineId ||
        !/^[a-zA-Z0-9:_-]{1,180}$/.test(image.engineId) ||
        !image.hostKeyFingerprint ||
        !image.imageId ||
        !dockerImageId.test(image.imageId)
      )
        continue;
      matches.set(release.id, {
        name: selector.name,
        imageId: image.imageId,
        platform: image.platform ?? null,
        engine: image.engineId,
        serverId: host,
        fingerprint: image.hostKeyFingerprint,
      });
    } catch {
      // Incomplete historical records do not establish a runtime identity.
    }
  }
  return matches;
}
