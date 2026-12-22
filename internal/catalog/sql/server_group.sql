select cast('SERVER_GROUP' as text) as kind, r.id as id, r.name as name,
        r.id as identifier, cast(null as text) as "projectId",
        cast(null as text) as "projectName",
        case when lower(r.id) = @term or lower(r.name) = @term then 0
          when lower(r.id) like @prefix escape '!' or lower(r.name) like @prefix escape '!' then 1 else 2 end as priority, cast(null as text) as image_context
        from server_groups r where not exists (select 1 from node_group_members m join nodes n on m.node_id=n.id
            where m.group_id=r.id and n.state<>'REMOVED' and n.type_id<>'server') and (lower(r.id) like @contains escape '!' or lower(r.name) like @contains escape '!')
