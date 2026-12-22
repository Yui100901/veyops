-- Targets and leases stay in the original queue. A route is frozen at
-- admission. Historical HTTPS targets keep their original gateway identity.
create table node_operation_routes (
    operation_id text primary key not null references node_action_targets(operation_id) on delete cascade,
    protocol text not null, endpoint_id text not null, endpoint_revision bigint not null,
    external_id text not null, route_revision bigint not null, dispatch_json text not null,
    receipt_protocol text not null, receipt_endpoint_id text not null, receipt_external_id text not null,
    receipt_endpoint_revision bigint not null, receipt_revision bigint not null, receipt_json text not null,
    origin_json text not null, transport_acked_at bigint, progress integer, last_progress_at bigint
);
create index node_route_endpoint on node_operation_routes(endpoint_id,external_id);
insert into node_operation_routes
 (operation_id,protocol,endpoint_id,endpoint_revision,external_id,route_revision,dispatch_json,
  receipt_protocol,receipt_endpoint_id,receipt_external_id,receipt_endpoint_revision,receipt_revision,receipt_json,origin_json)
 select x.operation_id,'GATEWAY',x.gateway_id,0,x.external_id,0,'{}',
 'HTTPS','https:direct',x.node_id,0,x.receipt_revision,'{}','{"kind":"LEGACY"}'
 from node_action_targets x;

-- Ingest receipts are separate from retained payloads. No bearer token,
-- plaintext command or connector credential ever belongs in this ledger.
create table node_message_records (
    node_id text not null references nodes(id) on delete cascade,
    message_id text not null, kind text not null, capability_id text not null, capability_version integer not null,
    protocol text not null, endpoint_id text not null, external_id text not null,
    observed_at bigint not null, received_at bigint not null, operation_id text, origin_json text not null,
    retained integer not null default 0, historical integer not null default 0,
    digest text not null, disposition text not null,
    primary key(node_id,kind,message_id)
);
create index node_message_expiry on node_message_records(received_at);
create index node_message_operation on node_message_records(operation_id);
