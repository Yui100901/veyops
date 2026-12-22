create table module_changes (
 revision bigint primary key,
 module_id text not null, action text not null, phase text not null,
 selection text not null, enabled_json text not null, affected_json text not null,
 actor_id text not null, reason text not null, impact_json text not null,
 created_at bigint not null, updated_at bigint not null, deadline_at bigint,
 problem text not null default ''
);
create table module_drain_work (
 revision bigint not null references module_changes(revision), kind text not null,
 work_id text not null, primary key(revision,kind,work_id)
);
