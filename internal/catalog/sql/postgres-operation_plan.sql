select cast('OPERATION_PLAN' as text) as kind, r.id as id, r.name as name,
        r.id as identifier, p.id as "projectId",
        p.name as "projectName",
        case when lower(r.id) = @term or lower(r.name) = @term then 0
          when lower(r.id) like @prefix escape '!' or lower(r.name) like @prefix escape '!' then 1 else 2 end as priority, cast(null as text) as image_context
        from operation_plans r join operation_plan_versions v
          on v.plan_id = r.id and v.version = r.current_version
          left join visible_projects p on p.id = (cast(v.definition_json as jsonb) ->> 'projectId')
          where r.enabled = 1 and ((cast(v.definition_json as jsonb) ->> 'projectId') is null or p.id is not null) and (lower(r.id) like @contains escape '!' or lower(r.name) like @contains escape '!')
