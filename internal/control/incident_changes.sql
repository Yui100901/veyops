WITH bounds(lo, hi, include_host, server, project, service, location, event, engine) AS (
  SELECT CAST(? AS bigint), CAST(? AS bigint), CAST(? AS integer), CAST(? AS text),
         CAST(? AS text), CAST(? AS text), CAST(? AS text), CAST(? AS text), CAST(? AS text)
), observed(instance) AS (/* instance list */),
runtime AS (
  SELECT o.*, u.username,
    CASE WHEN o.server_id=b.server AND o.type=b.engine AND o.instance_id IN (SELECT instance FROM observed) THEN 'INSTANCE'
         WHEN EXISTS (SELECT 1 FROM runtime_change_links link WHERE link.operation_id=o.id
              AND (link.location_id=b.location OR (link.project_id=b.project AND link.service_id=b.service))) THEN 'SERVICE'
         WHEN b.include_host=1 AND o.server_id=b.server THEN 'HOST' END AS relation
  FROM bounds b JOIN runtime_operations o ON o.created_at BETWEEN b.lo AND b.hi
  LEFT JOIN users u ON u.id=o.actor_id
), flows AS (
  SELECT r.*, u.username, COALESCE(r.execution_admitted_at,
         (SELECT MIN(n.started_at) FROM execution_node_runs n WHERE n.run_id=r.id)) AS started
  FROM bounds b JOIN service_monitor_responses a ON a.event_id=b.event
  JOIN execution_flow_runs r ON r.id=a.run_id AND r.deleted_at IS NULL
  LEFT JOIN users u ON u.id=r.created_by
), changes(key,kind,relation,started,finished,actor,origin,target,status,ref,project,host,task,instance,type) AS (
  SELECT 'r-'||id,action,relation,created_at,CAST(NULL AS bigint),username,'USER',name,status,id,CAST(NULL AS text),server_id,CAST(NULL AS text),instance_id,type
  FROM runtime WHERE relation IS NOT NULL
  UNION ALL
  SELECT 'd-'||d.id,CASE WHEN d.rollback_of_deployment_id IS NULL THEN 'DEPLOY' ELSE 'ROLLBACK' END,
         CASE WHEN p.project_id=b.project AND d.service_id=b.service THEN 'SERVICE' ELSE 'HOST' END,
         d.started_at,d.finished_at,u.username,p.trigger_type,COALESCE(x.server_name_snapshot,h.name,'未知'),d.status,t.id,p.project_id,d.server_id,t.id,NULL,NULL
  FROM bounds b JOIN deployment_records d ON (d.started_at BETWEEN b.lo AND b.hi OR d.finished_at BETWEEN b.lo AND b.hi)
  JOIN pipeline_runs p ON p.id=d.pipeline_run_id JOIN tasks t ON t.id=p.task_id
  LEFT JOIN users u ON u.id=t.created_by LEFT JOIN servers h ON h.id=d.server_id LEFT JOIN task_targets x ON x.id=d.task_target_id
  WHERE t.deleted_at IS NULL AND d.started_at IS NOT NULL AND ((p.project_id=b.project AND d.service_id=b.service) OR (b.include_host=1 AND d.server_id=b.server))
  UNION ALL
  SELECT 't-'||x.id,CASE WHEN c.id IS NULL THEN t.task_type WHEN c.restore_of IS NULL THEN 'CONFIG_APPLY' ELSE 'CONFIG_RESTORE' END,
         CASE WHEN a.id IS NOT NULL THEN 'RESPONSE' WHEN t.project_id=b.project AND t.service_id=b.service THEN 'SERVICE' ELSE 'HOST' END,
         x.started_at,x.finished_at,u.username,
         CASE WHEN EXISTS (SELECT 1 FROM operation_schedule_runs sc WHERE sc.task_id=t.id) THEN 'SCHEDULED'
              ELSE COALESCE((SELECT f.trigger_type FROM execution_node_runs n JOIN execution_flow_runs f ON f.id=n.run_id WHERE n.task_id=t.id LIMIT 1),t.origin) END,
         x.server_name_snapshot,COALESCE(c.result,x.status),t.id,t.project_id,x.server_id,t.id,NULL,NULL
  FROM bounds b JOIN task_targets x ON (x.started_at BETWEEN b.lo AND b.hi OR x.finished_at BETWEEN b.lo AND b.hi)
  JOIN tasks t ON t.id=x.task_id LEFT JOIN users u ON u.id=t.created_by
  LEFT JOIN service_monitor_responses a ON a.task_id=t.id AND a.event_id=b.event
  LEFT JOIN config_file_changes c ON c.task_id=x.task_id AND c.server_id=x.server_id
  WHERE t.deleted_at IS NULL AND t.task_type IN ('COMMAND','OPERATION_PLAN','CONFIG_FILE') AND x.started_at IS NOT NULL
    AND (a.id IS NOT NULL OR (t.project_id=b.project AND t.service_id=b.service) OR (b.include_host=1 AND x.server_id=b.server))
  UNION ALL
  SELECT 'x-'||id,'FLOW','RESPONSE',started,finished_at,username,COALESCE(trigger_type,'USER'),flow_name,status,id,project_id,NULL,NULL,NULL,NULL
  FROM flows,bounds WHERE started IS NOT NULL AND (started BETWEEN lo AND hi OR finished_at BETWEEN lo AND hi)
), timed AS (
  SELECT c.*,CASE WHEN finished BETWEEN lo AND hi THEN finished ELSE started END AS at FROM changes c,bounds
)
SELECT timed.* FROM timed,bounds WHERE at BETWEEN lo AND hi
