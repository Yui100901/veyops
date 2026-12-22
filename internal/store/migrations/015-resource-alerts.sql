-- Alert state and inbox delivery are committed alongside the graph receipt.
-- Keep the source keys after the normal run-retention window has elapsed.
create table resource_alert_cycles(
 id text primary key, project_id text not null, scope_hash text not null,
 source_kind text not null, source_id text not null, capability_id text not null,
 capability_version integer not null, field_key text not null, rule_key text not null,
 title text not null, opened_at bigint not null, opened_run text not null, opened_node text not null,
 resolved_at bigint, resolved_run text, resolved_node text
);
create unique index resource_alert_active on resource_alert_cycles(scope_hash) where resolved_at is null;
create index resource_alert_history on resource_alert_cycles(project_id,opened_at,id);
create table resource_signal_receipts(
 event_key text primary key, scope_hash text not null, cycle_id text references resource_alert_cycles(id),
 project_id text not null, kind text not null, run_id text not null, node_id text not null,
 observed_at bigint not null, created_at bigint not null, disposition text not null, delivered integer not null
);
create index resource_signal_cursor on resource_signal_receipts(scope_hash,observed_at);
create index resource_signal_history on resource_signal_receipts(run_id,node_id);
