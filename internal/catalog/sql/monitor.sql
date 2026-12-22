select cast('MONITOR' as text) as kind,r.id as id,r.name as name,
    coalesce(r.service_label,r.runtime_name,'独立监控') as identifier,
    r.project_id as "projectId",r.project_label as "projectName",
    case when lower(r.id)=@term or lower(r.name)=@term then 0
         when lower(r.name) like @prefix escape '!' then 1 else 2 end as priority,
    cast(null as text) as image_context
from {{monitors}} r
where lower(r.id) like @contains escape '!' or lower(r.name) like @contains escape '!'
   or lower(r.service_label) like @contains escape '!' or lower(r.runtime_name) like @contains escape '!'
