import { sql } from 'kysely';

/** Search the last successful observation of each current SSH endpoint. No remote I/O. */
export function imageInventorySearch(
  postgres: boolean,
  term: string,
  prefix: string,
  contains: string,
) {
  const endpointFields = sql`s.id, s.host, s.port, s.username, coalesce(s.host_key_fingerprint, '')`;
  const endpointMatches = postgres
    ? sql`cast(i.endpoint as jsonb) = jsonb_build_array(${endpointFields})`
    : sql`i.endpoint = json_array(${endpointFields})`;
  const entries = postgres
    ? sql`jsonb_array_elements(cast(i.images_json as jsonb)) entry(value)`
    : sql`json_each(i.images_json) entry`;
  const references = postgres
    ? sql`jsonb_array_elements_text(images.tags || images.digests) ref(value)`
    : sql`(select server_id, image_id, value from images, json_each(images.tags)
           union all select server_id, image_id, value from images, json_each(images.digests)) ref`;
  const joinRefs = postgres
    ? sql`left join lateral ${references} on true`
    : sql`left join ${references} using (server_id, image_id)`;

  const context = postgres
    ? sql`jsonb_build_object('serverId', server_id, 'imageId', image_id)::text`
    : sql`json_object('serverId', server_id, 'imageId', image_id)`;
  return sql`select * from (
    with images as (
      select s.id as server_id, s.name as server_name,
        entry.value ->> 'imageId' as image_id, entry.value -> 'tags' as tags,
        entry.value -> 'digests' as digests
      from server_image_inventories i join servers s on s.id = i.server_id
      cross join ${entries}
      where s.is_active = 1 and ${endpointMatches}
    ), matches as (
      select images.*, ref.value as reference,
        case when lower(ref.value) = ${term} or image_id = ${term} or substr(image_id,8,12) = ${term} then 0
             when lower(ref.value) like ${prefix} escape '!'
               or image_id like ${prefix} escape '!' or substr(image_id,8) like ${prefix} escape '!' then 1
             else 2 end as priority
      from images ${joinRefs}
      where lower(ref.value) like ${contains} escape '!' or image_id like ${contains} escape '!'
    ), ranked as (
      select matches.*, row_number() over (partition by server_id, image_id order by priority,
        case when reference like 'veyops-build/%' then 1 else 0 end,
        case when reference like '%@%' then 1 else 0 end, reference) as position
      from matches
    )
    select 'DOCKER_IMAGE' as kind, server_id || '/' || image_id as id,
      coalesce(reference, '无标签镜像') as name,
      server_name || ' · ' || substr(image_id,8,12) as identifier,
      cast(null as text) as "projectId", cast(null as text) as "projectName", priority,
      ${context} as image_context
    from ranked where position = 1
  ) image_hits`;
}

/** Registry /tags/list observes tags, not manifest digests. Only report identities it obtained. */
export function registryImageSearch(
  postgres: boolean,
  term: string,
  prefix: string,
  contains: string,
) {
  const context = postgres
    ? sql`jsonb_build_object('registryId', registry_id, 'repository', repository, 'tag', tag, 'after', page_after)::text`
    : sql`json_object('registryId', registry_id, 'repository', repository, 'tag', tag, 'after', page_after)`;
  return sql`select * from (
    with repos as (
      select r.id as registry_id, r.name as registry_name, p.repository,
        r.registry_url || '/' || p.repository as full_path
      from registry_repositories p join registries r on r.id = p.registry_id
    ), candidates as (
      select repos.*, cast(null as text) as tag, cast(null as text) as page_after,
        case when lower(repository) = ${term} or lower(full_path) = ${term} then 0
             when lower(repository) like ${prefix} escape '!' or lower(full_path) like ${prefix} escape '!' then 1
             else 2 end as priority
      from repos where lower(full_path) like ${contains} escape '!'
      union all
      select repos.*, t.tag, t.page_after,
        case when lower(t.tag) = ${term} or lower(repository || ':' || t.tag) = ${term}
               or lower(full_path || ':' || t.tag) = ${term} then 0
             when lower(t.tag) like ${prefix} escape '!'
               or lower(repository || ':' || t.tag) like ${prefix} escape '!'
               or lower(full_path || ':' || t.tag) like ${prefix} escape '!' then 1
             else 2 end as priority
      from repos join registry_tags t using (registry_id, repository)
      where lower(full_path || ':' || t.tag) like ${contains} escape '!'
    ), ranked as (
      select candidates.*, row_number() over (partition by registry_id, repository
        order by priority, case when tag is null then 0 else 1 end, tag) as position from candidates
    )
    select 'DOCKER_IMAGE' as kind, registry_id || '/' || repository as id,
      repository || coalesce(':' || tag, '') as name, registry_name as identifier,
      cast(null as text) as "projectId", cast(null as text) as "projectName", priority,
      ${context} as image_context from ranked where position = 1
  ) registry_hits`;
}
