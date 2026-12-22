-- A successful admission belongs to exactly one event, consumer and
-- consumer revision. The trace fence is shared across edits of a rule.
alter table resource_event_deliveries add column duplicates integer not null default 0;
create table flow_event_starts (
 run_id text primary key, project_id text not null, entry_id text not null, graph_version bigint not null,
 consumer_id text not null references resource_event_consumers(id) on delete cascade,
 revision bigint not null, event_id text not null, trace_id text not null, depth integer not null,
 source_kind text not null, source_id text not null, started_at bigint not null, expires_at bigint not null,
 unique(consumer_id,revision,event_id), unique(consumer_id,trace_id)
);
create index flow_event_reentry on flow_event_starts(consumer_id,source_kind,source_id,started_at);
create index flow_event_cleanup on flow_event_starts(started_at,run_id);
create index event_flow_consumers on resource_event_consumers(project_id,destination,enabled);
