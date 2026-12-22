-- Old projects retain the classic workspace if no profile row is present.
create table project_workspaces (
 project_id text primary key references projects(id) on delete cascade,
 flows_enabled integer not null, delivery_enabled integer not null,
 revision bigint not null, updated_at bigint not null
);
create table project_resource_links (
 id text primary key, project_id text not null references projects(id) on delete cascade,
 target_kind text not null, target_id text not null, target_version bigint not null default 0,
 source text not null, created_by text not null, created_at bigint not null,
 unique(project_id,target_kind,target_id)
);
create index project_link_resource on project_resource_links(target_kind,target_id,project_id);
create index project_link_project on project_resource_links(project_id,created_at,id);
insert into project_resource_links(id,project_id,target_kind,target_id,source,created_by,created_at)
select 'grant-'||g.id,g.project_id,g.target_kind,g.target_id,'GRANT',g.publisher_id,g.created_at
from project_resource_grants g join
(select min(id) as first_id from project_resource_grants where status in ('ACTIVE','PENDING') group by project_id,target_kind,target_id) s
on s.first_id=g.id;
