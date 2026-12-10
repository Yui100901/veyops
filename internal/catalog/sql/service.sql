select cast('SERVICE' as text) as kind, r.id as id, r.name as name,
        r.slug as identifier, p.id as "projectId",
        p.name as "projectName",
        case when lower(r.id) = @term or lower(r.name) = @term or lower(r.slug) = @term then 0
          when lower(r.id) like @prefix escape '!' or lower(r.name) like @prefix escape '!' or lower(r.slug) like @prefix escape '!' then 1 else 2 end as priority, cast(null as text) as image_context
        from services r join visible_projects p on p.id = r.project_id
          where r.archived_at is null and r.slug <> '_veyops_artifacts' and (lower(r.id) like @contains escape '!' or lower(r.name) like @contains escape '!' or lower(r.slug) like @contains escape '!' or exists (select 1 from service_addresses a where a.service_id = r.id
          and (lower(a.name) like @contains escape '!' or lower(a.url) like @contains escape '!')))
