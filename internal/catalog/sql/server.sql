select cast('SERVER' as text) as kind, r.id as id, r.name as name,
        r.host as identifier, cast(null as text) as "projectId",
        cast(null as text) as "projectName",
        case when lower(r.id) = @term or lower(r.name) = @term or lower(r.host) = @term or lower(r.host || ':' || cast(r.port as text)) = @term then 0
          when lower(r.id) like @prefix escape '!' or lower(r.name) like @prefix escape '!' or lower(r.host) like @prefix escape '!' then 1 else 2 end as priority, cast(null as text) as image_context
        from servers r where r.is_active = 1 and (lower(r.id) like @contains escape '!' or lower(r.name) like @contains escape '!' or lower(r.host) like @contains escape '!' or lower(r.host || ':' || cast(r.port as text)) like @contains escape '!')
