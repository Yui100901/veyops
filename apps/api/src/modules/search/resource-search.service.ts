import { Injectable } from '@nestjs/common';
import { sql, type RawBuilder } from 'kysely';
import { DatabaseService } from '../../core/database/database.service';
import { graphUnscopedArtifactServiceSlug } from '../pipelines/delivery-execution-profile';
import { operationProjectId } from '../projects/project-guards';
import { imageInventorySearch, registryImageSearch } from './image-inventory-search';
import { imageReferenceLabel } from '../images/image-operation.types';

export const resourceKinds = [
  'PROJECT',
  'SERVICE',
  'SERVER',
  'SERVER_GROUP',
  'DOCKER_IMAGE',
  'ARTIFACT_DEFINITION',
  'ARTIFACT_VERSION',
  'REPOSITORY',
  'ENVIRONMENT_SET',
  'OPERATION_PLAN',
] as const;
export type ResourceKind = (typeof resourceKinds)[number];
type SearchRow = {
  kind: ResourceKind;
  id: string;
  name: string;
  identifier: string;
  projectId: string | null;
  projectName: string | null;
  image_context: string | null;
};
type ImageContext =
  | { serverId: string; imageId: string }
  | { registryId: string; repository: string; tag: string | null; after: string | null };

const resultLimit = 30;
type Expression = RawBuilder<unknown>;
type Source = {
  from: Expression;
  id?: Expression;
  name?: Expression;
  identifier?: Expression;
  project?: boolean;
  extra?: Expression[];
  alsoMatches?: Expression;
};

@Injectable()
export class ResourceSearchService {
  constructor(private readonly database: DatabaseService) {}

  async search(query: string, kind?: ResourceKind) {
    if (!query) return { items: [], hasMore: false };
    const term = query.toLowerCase();
    const escaped = term.replace(/[!%_]/g, '!$&');
    const contains = `%${escaped}%`;
    const prefix = `${escaped}%`;
    const matches = (field: Expression, pattern = contains) =>
      sql`lower(${field}) like ${pattern} escape '!'`;
    const planProject =
      this.database.client === 'postgres'
        ? sql`cast(v.definition_json as jsonb) ->> 'projectId'`
        : sql`json_extract(v.definition_json, '$.projectId')`;

    // Only catalogue fields are searched. Variable values, credentials, commands and task payloads
    // never enter the result set. Project children use the same active parent as their detail pages.
    const sources: Record<Exclude<ResourceKind, 'DOCKER_IMAGE'>, Source> = {
      PROJECT: { from: sql`from visible_projects r where 1=1`, identifier: sql`r.slug` },
      SERVER: {
        from: sql`from servers r where r.is_active = 1`,
        identifier: sql`r.host`,
        extra: [sql`r.host || ':' || cast(r.port as text)`],
      },
      SERVER_GROUP: { from: sql`from server_groups r where 1=1` },
      SERVICE: {
        from: sql`from services r join visible_projects p on p.id = r.project_id
          where r.archived_at is null and r.slug <> ${graphUnscopedArtifactServiceSlug}`,
        identifier: sql`r.slug`,
        project: true,
        alsoMatches: sql`exists (select 1 from service_addresses a where a.service_id = r.id
          and (${matches(sql`a.name`)} or ${matches(sql`a.url`)}))`,
      },
      REPOSITORY: {
        from: sql`from repositories r join visible_projects p on p.id = r.project_id where r.archived_at is null`,
        identifier: sql`r.clone_url`,
        project: true,
      },
      ARTIFACT_DEFINITION: {
        from: sql`from project_artifact_definitions r join visible_projects p on p.id = r.project_id where 1=1`,
        identifier: sql`r.slug`,
        project: true,
      },
      ARTIFACT_VERSION: {
        from: sql`from artifacts r join visible_projects p on p.id = r.project_id
          left join project_artifact_definitions d on d.id = r.artifact_definition_id
          where r.temporary_root_id is null and r.lifecycle_state = 'ACTIVE' and r.pruned_at is null`,
        id: sql`coalesce(r.logical_artifact_id, r.id)`,
        name: sql`coalesce(d.name, r.artifact_name, r.artifact_type)`,
        identifier: sql`coalesce(r.image_tag, r.source_commit, r.logical_artifact_id, r.id)`,
        extra: [
          sql`r.id`,
          sql`r.source_commit`,
          sql`r.image_digest`,
          sql`r.archive_image_id`,
          ...(term.includes(':') ? [sql`r.image_repository || ':' || r.image_tag`] : []),
        ],
        alsoMatches: sql`exists (select 1 from artifact_sources s where s.artifact_id = r.id
          and ${matches(sql`s.commit_sha`)})`,
        project: true,
      },
      ENVIRONMENT_SET: {
        from: sql`from project_environment_sets r join visible_projects p on p.id = r.project_id
          where r.archived_at is null`,
        project: true,
      },
      OPERATION_PLAN: {
        from: sql`from operation_plans r join operation_plan_versions v
          on v.plan_id = r.id and v.version = r.current_version
          left join visible_projects p on p.id = (${planProject})
          where r.enabled = 1 and ((${planProject}) is null or p.id is not null)`,
        project: true,
      },
    };
    const searches = (kind ? [kind] : resourceKinds).map((type) => {
      if (type === 'DOCKER_IMAGE') {
        const postgres = this.database.client === 'postgres';
        return sql`${imageInventorySearch(postgres, term, prefix, contains)} union all ${registryImageSearch(postgres, term, prefix, contains)}`;
      }
      const source = sources[type];
      const id = source.id ?? sql`r.id`;
      const name = source.name ?? sql`r.name`;
      const identifier = source.identifier ?? id;
      const fields = [id];
      if (type !== 'ARTIFACT_VERSION' || kind === type) fields.push(name);
      if (source.identifier) fields.push(identifier);
      const searchable = [...fields, ...(source.extra ?? [])];
      const conditions = searchable.map((field) => matches(field));
      if (source.alsoMatches) conditions.push(source.alsoMatches);
      const ranked = sql`select cast(${type} as text) as kind, ${id} as id, ${name} as name,
        ${identifier} as identifier, ${source.project ? sql`p.id` : sql`cast(null as text)`} as "projectId",
        ${source.project ? sql`p.name` : sql`cast(null as text)`} as "projectName",
        case when ${sql.join(
          searchable.map((field) => sql`lower(${field}) = ${term}`),
          sql` or `,
        )} then 0
          when ${sql.join(
            fields.map((field) => matches(field, prefix)),
            sql` or `,
          )} then 1 else 2 end as priority, cast(null as text) as image_context
        ${source.from} and (${sql.join(conditions, sql` or `)})`;
      // Multiple physical copies of an artifact open the same version details.
      return type !== 'ARTIFACT_VERSION'
        ? ranked
        : sql`
        select kind, id, min(name) as name, min(identifier) as identifier, "projectId", "projectName",
          min(priority) as priority, cast(null as text) as image_context from (${ranked}) copies group by kind, id, "projectId", "projectName"`;
    });
    const { rows } = await sql<SearchRow>`with visible_projects as (
      select id, name, slug from projects where deleted_at is null and id <> ${operationProjectId}
    ), hits as (${sql.join(searches, sql` union all `)})
      select kind, id, name, identifier, "projectId", "projectName", image_context from hits
      order by priority, case when kind = 'ARTIFACT_VERSION' then 1 else 0 end,
        lower(name), kind, id limit ${resultLimit + 1}`.execute(this.database.db);
    return {
      items: rows.slice(0, resultLimit).map(({ projectId, projectName, image_context, ...row }) => {
        if (image_context) {
          const context = JSON.parse(image_context) as ImageContext;
          if ('serverId' in context)
            return { ...row, name: imageReferenceLabel(row.name, context.imageId), ...context };
          const { registryId, repository, tag, after } = context;
          return {
            ...row,
            name: imageReferenceLabel(row.name),
            registryId,
            repository,
            ...(tag && { tag }),
            ...(after && { after }),
          };
        }
        return projectId ? { ...row, projectId, projectName } : row;
      }),
      hasMore: rows.length > resultLimit,
    };
  }
}
