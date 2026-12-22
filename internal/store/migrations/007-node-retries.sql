-- Keep one successor per failed operation, even after its task is archived.
-- A new failure can in turn be retried from the successor's own snapshot.
alter table node_action_targets add column retry_task_id text;
create index node_review_device on node_action_targets(gateway_id,external_id) where status='NEEDS_ATTENTION';
