import { sql, type SqlBool } from 'kysely';

/** Imported by planning, trigger dispatch and artifact hydration so the service rule stays the same. */
export function artifactServiceScope(
  table: 'artifact' | 'artifacts',
  serviceId: string,
  artifactDefinitionId?: string,
) {
  const definition = sql.ref(table + '.artifact_definition_id');
  const project = sql.ref(table + '.project_id');
  const producer = sql.ref(table + '.service_id');
  const named = sql<SqlBool>`exists (
    select 1 from project_artifact_definitions as definition
    where definition.id = ${definition} and definition.project_id = ${project}
      and exists (
        select 1 from services as destination
        where destination.id = ${serviceId} and destination.project_id = definition.project_id
          and destination.archived_at is null
      )
      and (
        not exists (
          select 1 from project_artifact_definition_services as association
          where association.artifact_definition_id = definition.id
        )
        or exists (
          select 1 from project_artifact_definition_services as association
          where association.artifact_definition_id = definition.id
            and association.service_id = ${serviceId}
        )
      )
  )`;
  if (artifactDefinitionId)
    return sql<SqlBool>`${definition} = ${artifactDefinitionId} and ${named}`;
  return sql<SqlBool>`((${definition} is null and ${producer} = ${serviceId}) or ${named})`;
}
