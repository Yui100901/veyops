select cast('REPOSITORY' as text) as kind, r.id as id, r.name as name,
        r.clone_url as identifier, p.id as "projectId",
        p.name as "projectName",
        case when lower(r.id) = @term or lower(r.name) = @term or lower(r.clone_url) = @term then 0
          when lower(r.id) like @prefix escape '!' or lower(r.name) like @prefix escape '!' or lower(r.clone_url) like @prefix escape '!' then 1 else 2 end as priority, cast(null as text) as image_context
        from repositories r join visible_projects p on p.id = r.project_id where r.archived_at is null and (lower(r.id) like @contains escape '!' or lower(r.name) like @contains escape '!' or lower(r.clone_url) like @contains escape '!')
