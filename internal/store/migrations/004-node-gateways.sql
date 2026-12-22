-- Outbound credentials stay in the vault. Inbound identities are independent
-- random bearer tokens, with only a digest retained for authentication.
create table node_gateways (
    id text primary key not null, name text not null unique,
    origin text not null, address text not null, credential_id text not null references credentials(id),
    status text not null check(status in ('ACTIVE','DISABLED')),
    revision bigint not null default 1, created_at bigint not null, updated_at bigint not null
);
create index node_gateway_keys on node_gateways(credential_id);
create table node_gateway_operations (
    gateway_id text not null references node_gateways(id) on delete cascade,
    capability_id text not null, capability_version integer not null,
    operation text not null, parameters_json text not null,
    primary key(gateway_id,capability_id,capability_version),
    foreign key(capability_id,capability_version) references node_capabilities(id,version)
);
create table node_gateway_devices (
    node_id text primary key not null references nodes(id) on delete cascade,
    gateway_id text not null references node_gateways(id), external_id text not null,
    revision bigint not null default 1, unique(gateway_id,external_id)
);
create table node_identities (
    node_id text not null, capability_id text not null, capability_version integer not null,
    purpose text not null check(purpose in ('REPORT','RECEIPT')), digest text unique,
    status text not null check(status in ('ACTIVE','DISABLED')),
    revision bigint not null default 1, updated_at bigint not null,
    primary key(node_id,capability_id,purpose),
    foreign key(node_id,capability_id) references node_bindings(node_id,capability_id) on delete cascade,
    foreign key(capability_id,capability_version) references node_capabilities(id,version),
    check ((status='DISABLED' and digest is null) or (status='ACTIVE' and digest is not null))
);
create table node_ingress_limits (
    subject text primary key not null, window_start bigint not null, hits integer not null
);
