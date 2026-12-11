WITH input AS (SELECT CAST($1 AS text) AS id, CAST($2 AS bigint) AS at),
task AS (
  SELECT t.*, input.at, {{payload}} AS payload, {{result}} AS result
  FROM input JOIN tasks t ON t.id=input.id JOIN projects p ON p.id=t.project_id
  WHERE p.deleted_at IS NULL AND t.task_type IN ('PIPELINE','SERVICE_PROTECTION')
    AND t.status IN ('SUCCESS','PARTIAL_FAILED','FAILED','TIMED_OUT','NEEDS_ATTENTION')
), config AS (
  SELECT task.*, payload->'serviceProtection'->>'action' AS action,
    payload->'pipeline'->>'mode' AS mode, payload->'pipeline'->>'rollbackOfDeploymentId' AS rollback_id
  FROM task
), rollbacks AS (
  SELECT d.status,d.release_version FROM task_targets x JOIN task ON x.task_id=task.id
  JOIN deployment_records d ON d.task_target_id=x.id WHERE d.rollback_of_deployment_id IS NOT NULL
), stages AS (
  SELECT CASE WHEN action IS NOT NULL THEN 'SERVICE_PROTECTION' WHEN mode='BUILD_ONLY' THEN 'BUILD'
    WHEN rollback_id IS NOT NULL THEN 'ROLLBACK' ELSE 'DEPLOY' END AS stage, 0 AS automatic_rollback
  FROM config WHERE action IS NOT NULL OR payload->'pipeline' IS NOT NULL
  UNION ALL
  SELECT 'ROLLBACK',1 FROM config WHERE action IS NULL AND coalesce(mode,'')<>'BUILD_ONLY'
    AND rollback_id IS NULL AND EXISTS (SELECT 1 FROM rollbacks)
), results AS (
  SELECT s.stage,x.status FROM stages s CROSS JOIN task JOIN task_targets x ON x.task_id=task.id WHERE s.automatic_rollback=0
  UNION ALL
  SELECT s.stage,config.status FROM stages s CROSS JOIN config WHERE s.stage='SERVICE_PROTECTION'
    AND NOT EXISTS(SELECT 1 FROM task_targets x WHERE x.task_id=config.id)
  UNION ALL
  SELECT s.stage,r.status FROM stages s CROSS JOIN rollbacks r WHERE s.automatic_rollback=1
), counts AS (
  SELECT s.stage,s.automatic_rollback,
    count(CASE WHEN r.status='SUCCESS' THEN 1 END) AS success,
    count(CASE WHEN r.status IN ('FAILED','PARTIAL_FAILED','TIMED_OUT') THEN 1 END) AS failed,
    count(CASE WHEN r.status IN ('NEEDS_ATTENTION','RUNNING') THEN 1 END) AS attention,
    count(r.status) AS total
  FROM stages s LEFT JOIN results r ON r.stage=s.stage GROUP BY s.stage,s.automatic_rollback
), evidence AS (
  SELECT c.*,config.id AS task_id,config.project_id,config.service_id,config.environment_id,config.at,config.action,
    CASE WHEN automatic_rollback=0 THEN config.status WHEN attention>0 THEN 'NEEDS_ATTENTION'
      WHEN failed>0 AND success>0 THEN 'PARTIAL_FAILED' WHEN success>0 THEN 'SUCCESS' ELSE 'FAILED' END AS status,
    CASE WHEN stage='BUILD' AND CAST(config.payload->'pipeline'->>'deployAfterBuild' AS text) IN ('true','1')
      AND coalesce(config.result->>'deploymentTaskId','')='' THEN 'true' ELSE 'false' END AS skipped_deploy
  FROM counts c CROSS JOIN config
), releases AS (
  SELECT DISTINCT release_version FROM rollbacks WHERE status='SUCCESS' AND length(release_version) BETWEEN 40 AND 64 AND {{hex_release}}
)
INSERT INTO notification_events(id,task_id,project_id,service_id,environment_id,stage,level,status,summary_json,created_at)
SELECT {{uuid}},task_id,project_id,service_id,environment_id,stage,
  CASE WHEN status='SUCCESS' AND stage<>'ROLLBACK' THEN 'NORMAL'
    WHEN status='SUCCESS' OR (status='PARTIAL_FAILED' AND stage<>'ROLLBACK') THEN 'WARNING' ELSE 'FAILURE' END,status,
  '{"success":'||success||',"failed":'||failed||',"skipped":'||(total-success-failed-attention)||',"needsAttention":'||attention||
  ',"deploymentSkipped":'||skipped_deploy||',"releases":['||
  CASE WHEN stage='ROLLBACK' THEN coalesce((SELECT string_agg('"'||release_version||'"', ',' ORDER BY release_version) FROM releases),'') ELSE '' END||']'||
  CASE WHEN action IN ('BACKUP','VERIFY','CLEANUP') THEN ',"protectionAction":"'||action||'"' ELSE '' END||'}',at
FROM evidence WHERE 1=1 ON CONFLICT(task_id,stage) DO NOTHING RETURNING id
