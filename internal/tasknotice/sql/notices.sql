WITH event AS (
  SELECT e.*,t.created_by,{{payload}} AS payload FROM notification_events e JOIN tasks t ON t.id=e.task_id WHERE e.id=$1
), audience AS (
  SELECT event.*,coalesce(payload->'serviceProtection'->>'trigger',payload->'pipeline'->>'triggerType','MANUAL') AS trigger_type FROM event
)
INSERT INTO user_notifications(id,event_id,user_id,created_at)
SELECT {{uuid}},e.id,u.id,e.created_at FROM audience e CROSS JOIN users u
WHERE u.status='ACTIVE' AND u.role IN ('ADMIN','OPERATOR','VIEWER') AND
  ((e.trigger_type IN ('','MANUAL') AND u.id=e.created_by) OR
   (e.trigger_type NOT IN ('','MANUAL') AND EXISTS(SELECT 1 FROM notification_subscriptions s WHERE s.user_id=u.id AND s.project_id=e.project_id AND s.stage=e.stage)))
