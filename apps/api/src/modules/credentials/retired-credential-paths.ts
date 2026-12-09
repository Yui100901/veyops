import type { Transaction } from 'kysely';
import type { Database } from '../../core/database/schema';
import {
  projectResourceReferences,
  type ProjectResourceType,
} from '../projects/project-resource-references';

export interface RetiredCredentialPath {
  credentialId: string;
  flowId?: string;
  flowName?: string;
  nodeId?: string;
  path: string;
}

// A retired version no longer resolves its servers and repositories against live bindings.
export async function retiredCredentialPaths(
  tx: Transaction<Database>,
  project: string,
  versionId: string,
) {
  const refs = (await projectResourceReferences(tx, project, { states: ['RUNNABLE'] })).filter(
    (r) => r.sourceKind === 'GRAPH' && r.sourceId === versionId,
  );
  const ids = (type: ProjectResourceType) => [
    ...new Set(refs.filter((r) => r.resourceType === type).map((r) => r.resourceId)),
  ];
  const hosts = ids('SERVER'),
    repos = ids('REPOSITORY'),
    registries = ids('REGISTRY'),
    sets = ids('ENVIRONMENT_SET');
  const [h, r, m, v] = await Promise.all([
    hosts.length
      ? tx
          .selectFrom('servers')
          .select(['id', 'name', 'credential_id'])
          .where('id', 'in', hosts)
          .execute()
      : [],
    repos.length
      ? tx
          .selectFrom('repositories')
          .select(['id', 'name', 'credential_id'])
          .where('id', 'in', repos)
          .execute()
      : [],
    registries.length
      ? tx
          .selectFrom('registries')
          .select(['id', 'name', 'credential_id'])
          .where('id', 'in', registries)
          .execute()
      : [],
    sets.length
      ? tx
          .selectFrom('project_environment_set_variables')
          .select(['environment_set_id as id', 'key as name', 'credential_id'])
          .where('environment_set_id', 'in', sets)
          .execute()
      : [],
  ]);
  const indexed = new Map<string, { credential_id: string | null; name: string }[]>();
  for (const [kind, rows] of [
    ['SERVER', h],
    ['REPOSITORY', r],
    ['REGISTRY', m],
    ['ENVIRONMENT_SET', v],
  ] as const) {
    for (const row of rows) {
      const key = kind + '/' + row.id;
      const list = indexed.get(key) ?? [];
      list.push(row);
      indexed.set(key, list);
    }
  }
  const paths: RetiredCredentialPath[] = [];
  for (const ref of refs) {
    for (const row of indexed.get(ref.resourceType + '/' + ref.resourceId) ?? []) {
      if (row.credential_id)
        paths.push({
          credentialId: row.credential_id,
          flowId: ref.flowId,
          flowName: ref.flowName,
          nodeId: ref.nodeId,
          path: [
            row.name,
            ref.viaGroupName,
            ref.viaTargetName,
            ref.nodeName,
            ref.fieldId,
            ref.viaGroupId || ref.viaTargetId ? '当时的候选目标' : null,
          ]
            .filter(Boolean)
            .join(' → '),
        });
    }
  }
  return paths;
}
