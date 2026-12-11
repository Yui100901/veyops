INSERT INTO notification_mail(id,notification_id,status,available_at)
SELECT {{uuid}},n.id,'PENDING',n.created_at FROM user_notifications n
JOIN notification_events e ON e.id=n.event_id JOIN notification_preferences p ON p.user_id=n.user_id
WHERE e.id=$1 AND p.email_enabled=1 AND p.verified_at IS NOT NULL AND p.verified_at<=n.created_at
  AND p.email IS NOT NULL AND p.email<>'' AND
  (p.minimum_level='NORMAL' OR (p.minimum_level='WARNING' AND e.level IN ('WARNING','FAILURE')) OR (p.minimum_level='FAILURE' AND e.level='FAILURE'))
