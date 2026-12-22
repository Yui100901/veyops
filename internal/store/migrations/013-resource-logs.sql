-- Per-resource offsets are allocated inside the ingestion transaction. A
-- later commit can never appear behind the resume cursor of a live reader.
create table resource_log_offsets(
    source_kind text not null, source_id text not null, last_position bigint not null,
    primary key(source_kind,source_id)
);
create table resource_log_entries(
    id text primary key, source_kind text not null, source_id text not null, ordinal bigint not null,
    message_id text not null, capability_id text not null default '', capability_version integer not null default 0,
    service_entry_id text references service_log_entries(id) on delete cascade, location_id text not null default '',
    protocol text not null, level text not null, observed_at bigint not null, received_at bigint not null,
    live integer not null, message text not null, digest text not null, diagnostic text not null default '',
    unique(source_kind,source_id,message_id),unique(source_kind,source_id,ordinal)
);
create index log_resource_expiry on resource_log_entries(received_at);
create index log_resource_capability on resource_log_entries(source_id,capability_id,capability_version,ordinal);
create table resource_log_rules(
    id text not null, version integer not null, source_kind text not null, source_id text not null,
    capability_id text not null, capability_version integer not null,
    name text not null, spec_json text not null, author_id text not null, published_at bigint not null, enabled integer not null,
    primary key(id,version)
);
create unique index log_active_revision on resource_log_rules(id) where enabled=1;
create index log_rule_scope on resource_log_rules(source_kind,source_id,enabled);
create table resource_log_matches(
    log_id text not null references resource_log_entries(id) on delete cascade,
    rule_id text not null, rule_version integer not null, status text not null,
    live integer not null, created_at bigint not null, processed_at bigint,
    reason text not null default '', result_id text not null default '',
    primary key(log_id,rule_id,rule_version),
    foreign key(rule_id,rule_version) references resource_log_rules(id,version)
);
create index pending_log_match on resource_log_matches(status,created_at,log_id);
