-- One revision per edit. A rule belongs to its original, non-transferable subscription grant.
create table property_rules (
 id text primary key, project_id text not null, user_id text not null,
 grant_id text not null references project_resource_grants(id) on delete cascade,
 grant_revision bigint not null, revision bigint not null, enabled integer not null,
 field_key text not null, settings_json text not null,
 created_at bigint not null, updated_at bigint not null
);
create index property_rule_owner on property_rules(grant_id,grant_revision,user_id);
create table property_rule_states (
 rule_id text not null references property_rules(id) on delete cascade, node_id text not null references nodes(id) on delete cascade,
 capability_id text not null, capability_version integer not null, revision bigint not null,
 state_json text not null, expires_at bigint not null, next_at bigint not null,
 primary key(rule_id,node_id)
);
create index property_rule_source on property_rule_states(node_id,capability_id,capability_version);
create index property_rule_expiry on property_rule_states(expires_at,rule_id,node_id);
