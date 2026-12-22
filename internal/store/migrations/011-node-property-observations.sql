-- Legacy snapshots keep their original data_json, message ID and times.
-- Their per-field metadata can be projected without rewriting old history.
alter table node_report_latest add column properties_json text not null default '{}';
alter table node_reports add column attributes_json text not null default '{}';
alter table node_reports add column advanced_json text not null default '[]';
alter table node_reports add column live_json text not null default '[]';

-- Only typed non-secret setting values are eligible. Verification is
-- independent of the task outcome, including success and manual review.
create table node_property_checks (
    operation_id text not null references node_action_targets(operation_id) on delete cascade,
    node_id text not null references nodes(id) on delete cascade,
    capability_id text not null, capability_version integer not null, field_key text not null,
    expected_json text not null, within_seconds integer not null,
    measured_json text, message_id text, observed_at bigint, received_at bigint, protocol text,
    primary key (operation_id,capability_id,capability_version,field_key),
    foreign key (capability_id,capability_version) references node_capabilities(id,version)
);
create index node_check_current on node_property_checks(node_id,capability_id,capability_version,field_key);
