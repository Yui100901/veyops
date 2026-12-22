create table project_operations (
 id text primary key, project_id text not null references projects(id) on delete cascade,
 name text not null, revision bigint not null, enabled integer not null,
 contract_json text not null, updated_by text not null, updated_at bigint not null,
 unique(project_id,name)
);
create table project_operation_calls (
 run_id text primary key references execution_flow_runs(id) on delete cascade,
 operation_id text not null references project_operations(id), revision bigint not null,
 project_id text not null, flow_id text not null, graph_version bigint not null,
 actor_id text not null, source text not null, caller_project_id text, parent_run_id text,
 node_run_id text unique, contract_json text not null, inputs_json text not null,
 created_at bigint not null, deadline_at bigint not null
);
create index operation_history on project_operation_calls(operation_id,created_at);
create index operation_parent on project_operation_calls(parent_run_id);
