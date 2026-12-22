-- Each permit is a project capability. Scope changes, revocations and
-- revisions of approved terms never transfer to an already queued action.
create table project_resource_grants (
    id text primary key not null, project_id text not null references projects(id),
    subject_id text not null references users(id), publisher_id text not null references users(id),
    approver_id text references users(id), target_kind text not null, target_id text not null,
    purpose text not null check(purpose in ('READ','LOG','SUBSCRIBE','CONTROL','AUTOMATE')),
    capability_id text not null, capability_version integer not null,
    terms_json text not null, status text not null check(status in ('PENDING','ACTIVE','REVOKED')),
    revision bigint not null default 1, created_at bigint not null, updated_at bigint not null
);
create index resource_grants_by_subject on project_resource_grants(project_id,subject_id,status,purpose);
create index resource_grants_by_target on project_resource_grants(target_kind,target_id,status);
alter table node_action_previews add column grant_id text references project_resource_grants(id);
create table project_grant_usage (
    task_id text primary key not null references tasks(id) on delete cascade,
    grant_id text not null references project_resource_grants(id),
    grant_revision bigint not null, source text not null, entry_id text not null, rule_id text not null,
    subject_id text not null, publisher_id text not null, created_at bigint not null
);
create index resource_grant_tasks on project_grant_usage(grant_id,created_at);
