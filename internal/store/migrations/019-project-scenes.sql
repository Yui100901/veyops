create table project_scene_sets (
 project_id text primary key references projects(id) on delete cascade,
 roles_json text not null, revision bigint not null, updated_at bigint not null
);
create table project_scene_instances (
 project_id text not null references project_scene_sets(project_id) on delete cascade,
 instance_id text not null, spec_json text not null, revision bigint not null,
 mapping_key text not null, updated_at bigint not null,
 primary key(project_id,instance_id)
);
create table project_scene_sources (
 project_id text not null, role_id text not null, node_id text not null, instance_id text not null,
 primary key(project_id,role_id,node_id),
 foreign key(project_id,instance_id) references project_scene_instances(project_id,instance_id) on delete cascade
);
create index scene_source_by_instance on project_scene_sources(project_id,instance_id);
