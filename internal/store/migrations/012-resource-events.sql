-- Source records and subscriber work are appended in the same transaction.
-- A publication can have no matching subscribers.
create table resource_events (
    id text primary key, source_kind text not null, source_id text not null, project_id text not null default '',
    source_version bigint not null default 0, origin text not null, event_key text not null,
    event_type text not null, type_version integer not null, level text not null,
    capability_id text not null default '', capability_version integer not null default 0,
    occurred_at bigint not null, received_at bigint not null, live integer not null,
    data_json text not null, trace_id text not null, cause_id text not null default '',
    depth integer not null default 0, evidence_json text not null default '{}', digest text not null,
    unique(source_kind,source_id,origin,event_key)
);
create index resource_event_stream on resource_events(source_kind,source_id,received_at,id);
create index resource_event_project on resource_events(project_id,received_at,id);
create index resource_event_expiry on resource_events(received_at,id);
create table resource_event_consumers (
    id text primary key, project_id text not null, user_id text not null, grant_id text not null, grant_revision bigint not null,
    topic text not null, type_version integer not null, revision bigint not null, destination text not null,
    enabled integer not null, created_at bigint not null, settings_json text not null default '{}'
);
create index event_consumer_owner on resource_event_consumers(grant_id,user_id,enabled);
create table resource_event_targets (
    consumer_id text not null references resource_event_consumers(id) on delete cascade,
    source_kind text not null, source_id text not null,
    capability_id text not null default '', capability_version integer not null default 0,
    primary key(consumer_id,source_kind,source_id,capability_id,capability_version)
);
create index event_target_source on resource_event_targets(source_kind,source_id,capability_id,capability_version);
create table resource_event_deliveries (
    event_id text not null references resource_events(id) on delete cascade,
    consumer_id text not null references resource_event_consumers(id) on delete cascade, revision bigint not null,
    status text not null, attempts integer not null default 0, due_at bigint not null, updated_at bigint not null,
    reason text not null default '', result_id text not null default '',
    primary key(event_id,consumer_id,revision)
);
create index event_delivery_due on resource_event_deliveries(status,due_at,event_id);
create index event_delivery_inbox on resource_event_deliveries(consumer_id,updated_at,event_id);
create table node_presence (
    node_id text not null references nodes(id) on delete cascade, capability_id text not null, capability_version integer not null,
    protocol text not null, endpoint_id text not null, last_live bigint not null,
    state text not null default 'UNKNOWN', changed_at bigint not null default 0, pending_since bigint not null default 0,
    expires_at bigint not null,
    primary key(node_id,capability_id,capability_version)
);
create index node_presence_expiry on node_presence(expires_at,state);
