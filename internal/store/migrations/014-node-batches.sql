-- The roster in node_action_targets is immutable. Store the boundaries and
-- original release decision separately from later manual reconciliations.
create table node_action_batches (
 task_id text not null references tasks(id) on delete cascade,
 sequence integer not null, first_position integer not null, planned integer not null,
 canary integer not null, success_percent integer not null,
 status text not null default 'PENDING', reason text not null default '',
 successful integer not null default 0, failed integer not null default 0,
 uncertain integer not null default 0, cancelled integer not null default 0,
 started_at bigint, decided_at bigint,
 primary key(task_id,sequence),
 unique(task_id,first_position),
 check(status in ('PENDING','RUNNING','PASSED','STOPPED','CANCELLED','PAUSED')),
 check(planned between 1 and 100 and first_position>=0 and first_position+planned<=100 and success_percent between 1 and 100)
);
