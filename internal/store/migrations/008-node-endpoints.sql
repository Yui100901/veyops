-- The adapter column is retained for old clients and the builtin SSH contract.
-- Existing identities, bindings and gateway device rows remain authoritative
-- until an explicit per-capability route replaces them in one transaction.
alter table node_capabilities add column policy_json text not null default '{}';

create table node_endpoints (
    id text primary key not null, name text not null unique, protocol text not null,
    credential_id text references credentials(id), config_json text not null default '{}',
    status text not null check(status in ('ACTIVE','DISABLED')),
    revision bigint not null default 1, created_at bigint not null, updated_at bigint not null
);
create table node_channel_routes (
    node_id text not null, capability_id text not null, capability_version integer not null,
    purpose text not null check(purpose in ('REPORT','DISPATCH','RECEIPT')),
    endpoint_id text not null references node_endpoints(id),
    external_id text not null, fields_json text not null default '{}', revision bigint not null,
    primary key(node_id,capability_id,purpose),
    foreign key(node_id,capability_id) references node_bindings(node_id,capability_id) on delete cascade,
    foreign key(capability_id,capability_version) references node_capabilities(id,version)
);
create index node_channel_route_source on node_channel_routes(endpoint_id,external_id,purpose);
