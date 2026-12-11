with inventory as (
 select a.id, coalesce(a.logical_artifact_id,a.id) as logical_id, a.created_at,
        a.project_id, a.service_id, coalesce(build.environment_id,'') as environment_id,
        coalesce(a.graph_run_id,a.pipeline_run_id) as run_id,
        case when a.graph_run_id is not null then graph.status else task.status end as run_status,
        a.temporary_root_id, root.status as root_status, a.pinned_at
 from artifacts a
 left join execution_flow_runs root on root.id=a.temporary_root_id
 left join execution_flow_runs graph on graph.id=a.graph_run_id
 left join pipeline_runs build on build.id=a.pipeline_run_id
 left join tasks task on task.id=build.task_id
 where a.lifecycle_state='ACTIVE' and (a.temporary_root_id is not null or
       (@persistent=1 and a.physical_json is not null))
), runs as (
 select project_id,service_id,environment_id,run_id,max(created_at) as produced
 from inventory where temporary_root_id is null and run_status in ('SUCCESS','PARTIAL_FAILED')
 group by project_id,service_id,environment_id,run_id
), ranked as (
 select runs.*,row_number() over(partition by project_id,service_id,environment_id order by produced desc,run_id desc) as position
 from runs
)
select i.id,i.logical_id,i.created_at,i.project_id,i.service_id,i.environment_id,
       coalesce(r.position,0), i.temporary_root_id
from inventory i left join ranked r on r.project_id=i.project_id and r.service_id=i.service_id
 and r.environment_id=i.environment_id and r.run_id=i.run_id
where i.pinned_at is null
 and ((i.temporary_root_id is not null and i.root_status in ('SUCCESS','FAILED','PARTIAL_FAILED','TIMED_OUT','CANCELLED'))
      or (i.temporary_root_id is null and (i.run_status is null or i.run_status in ('SUCCESS','FAILED','PARTIAL_FAILED','TIMED_OUT','CANCELLED'))))
 and (i.created_at>@afterTime or (i.created_at=@afterTime and i.id>@afterID))
order by i.created_at,i.id
