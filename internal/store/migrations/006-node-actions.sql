-- Unconfirmed previews hold an encrypted intent, including command text.
-- Erase it at confirmation. Retain only the idempotency mapping thereafter.
create table node_action_previews (
    id text primary key not null, actor_id text not null,
    intent_sealed text not null, stamp text not null, expires_at bigint not null,
    confirmation_id text, task_id text unique, created_at bigint not null,
    unique(actor_id,confirmation_id)
);
create index node_preview_expiry on node_action_previews(expires_at) where task_id is null;

-- These targets never occupy an SSH server queue. Store independent operation
-- and device identities so group edits cannot change a task already accepted.
create table node_action_targets (
    operation_id text primary key not null, task_id text not null references tasks(id) on delete cascade,
    position integer not null, node_id text not null references nodes(id), node_name text not null,
    type_id text not null, type_version integer not null,
    capability_id text not null, capability_version integer not null,
    gateway_id text not null, external_id text not null, credential_id text not null,
    binding_stamp text not null, receipt_revision bigint not null,
    queued_at bigint not null, status text not null default 'PENDING'
    check(status in ('PENDING','DISPATCHING','ACCEPTED','SUCCESS','FAILED','CANCELLED','NEEDS_ATTENTION')),
    sent_at bigint, deadline_at bigint, finished_at bigint, result_json text, error_summary text,
    receipt_hash text, resolution text, resolved_at bigint, resolved_by text,
    unique(task_id,position), unique(task_id,node_id),
    foreign key(capability_id,capability_version) references node_capabilities(id,version)
);
create index node_action_queue on node_action_targets(node_id,status,queued_at);
create unique index node_action_inflight on node_action_targets(node_id) where status in ('DISPATCHING','ACCEPTED');
create unique index node_action_device_inflight on node_action_targets(gateway_id,external_id) where status in ('DISPATCHING','ACCEPTED');
create index node_action_source on node_action_targets(capability_id,capability_version);

create table node_receipt_evidence (
    operation_id text not null references node_action_targets(operation_id) on delete cascade,
    receipt_hash text not null, received_at bigint not null,
    disposition text not null, outcome text not null, result_json text not null,
    primary key(operation_id,receipt_hash)
);
