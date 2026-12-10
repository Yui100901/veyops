with recursive targets(project, service, host) as (
        select project_id, id, cast('0' as text) from services where id in (select value from json_each(@services))
        union all
        select t.project, t.service, (
          select cast(coalesce('1' || "r"."execution_server_id", '0') as text) from execution_flow_runs r
          where r.project_id = t.project and (cast(json_extract("r"."inputs_json", '$.simplified.serviceId') as text)) = t.service and r.deleted_at is null and cast(coalesce('1' || "r"."execution_server_id", '0') as text) > t.host order by cast(coalesce('1' || "r"."execution_server_id", '0') as text) limit 1
        ) from targets t where t.host is not null
      )
      select a.id, t.service as "serviceId", a.execution_server_id as "serverId", a.flow_name as name,
        a.status, a.created_at as "startedAt", a.finished_at as "finishedAt"
      from targets t join execution_flow_runs a on a.id = (select r.id
      from execution_flow_runs r where r.project_id = t.project and (cast(json_extract("r"."inputs_json", '$.simplified.serviceId') as text)) = t.service and r.deleted_at is null and cast(coalesce('1' || "r"."execution_server_id", '0') as text) = t.host and exists (
        select 1 from execution_node_runs n where n.run_id = r.id and n.node_type = 'SHELL'
      ) order by r.created_at desc, r.id desc limit 1)
      where t.host is not null order by a.created_at desc, a.id desc
