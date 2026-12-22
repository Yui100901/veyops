-- The latest reading survives pruning. It has no foreign key to the
-- rolling history; an offline device must still show its last stale value.
create table node_reports (
    node_id text not null references nodes(id) on delete cascade,
    message_id text not null, capability_id text not null, capability_version integer not null,
    observed_at bigint not null, received_at bigint not null, data_json text not null,
    primary key (node_id,message_id),
    foreign key (capability_id,capability_version) references node_capabilities(id,version)
);
create index node_report_contact on node_reports(node_id,received_at);
create index node_report_history on node_reports(node_id,capability_id,capability_version,observed_at,message_id);
create index node_report_expiry on node_reports(observed_at,node_id,message_id);
create table node_report_latest (
    node_id text not null references nodes(id) on delete cascade,
    capability_id text not null, capability_version integer not null, message_id text not null,
    observed_at bigint not null, received_at bigint not null, data_json text not null,
    primary key (node_id,capability_id,capability_version),
    foreign key (capability_id,capability_version) references node_capabilities(id,version)
);
