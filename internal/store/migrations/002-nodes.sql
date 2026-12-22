-- Only the registry owns custom devices. A server can only be registered
-- through the existing SSH profile with the same id.
create table node_categories (
    id text primary key not null, name text not null unique,
    builtin integer not null default 0, revision bigint not null default 1
);
create table node_types (
    id text primary key not null, name text not null unique,
    category_id text not null references node_categories(id),
    builtin integer not null default 0, revision bigint not null default 1
);
create table node_type_versions (
    type_id text not null references node_types(id), version integer not null,
    state text not null check (state in ('DRAFT','PUBLISHED','DISABLED')),
    fields_json text not null default '[]', summary_json text not null default '[]',
    revision bigint not null default 1, primary key (type_id,version)
);
create table node_capabilities (
    id text not null, version integer not null, name text not null,
    state text not null check (state in ('DRAFT','PUBLISHED','DISABLED')),
    direction text not null check (direction in ('ACTION','REPORT')),
    adapter text not null, permission text not null,
    batch integer not null check (batch in (0,1) and (batch=0 or direction='ACTION')),
    fields_json text not null default '[]', result_json text not null default '[]',
    builtin integer not null default 0, revision bigint not null default 1,
    primary key (id,version)
);
create table node_type_capabilities (
    type_id text not null, type_version integer not null, capability_id text not null,
    capability_version integer not null, position integer not null,
    primary key (type_id,type_version,capability_id),
    foreign key (type_id,type_version) references node_type_versions(type_id,version) on delete cascade,
    foreign key (capability_id,capability_version) references node_capabilities(id,version)
);
create index node_template_cap on node_type_capabilities(capability_id,capability_version);

create table nodes (
    id text primary key not null, server_id text unique references servers(id) on delete cascade,
    type_id text not null, type_version integer not null,
    name text not null, description text not null default '', tags_json text not null default '[]',
    properties_json text not null default '{}', state text not null default 'ACTIVE',
    revision bigint not null default 1, created_at bigint not null, updated_at bigint not null,
    check ((type_id='server' and server_id is not null and server_id=id) or (type_id<>'server' and server_id is null)),
    check (state in ('ACTIVE','PAUSED','REMOVED')),
    foreign key (type_id,type_version) references node_type_versions(type_id,version)
);
create index nodes_by_type on nodes(type_id,type_version,state);
create index nodes_directory on nodes(state,name,id);
create table node_bindings (
    node_id text not null references nodes(id) on delete cascade,
    capability_id text not null, capability_version integer not null,
    enabled integer not null default 1 check (enabled in (0,1)),
    source text not null default 'TEMPLATE', limits_json text not null default '{}',
    interval_seconds integer not null default 300, revision bigint not null default 1,
    primary key(node_id, capability_id),
    foreign key(capability_id,capability_version) references node_capabilities(id,version)
);
create index node_binding_cap on node_bindings(capability_id,capability_version);
create table node_credential_refs (
    node_id text not null references nodes(id) on delete cascade,
    field_key text not null, credential_id text not null references credentials(id),
    primary key(node_id,field_key)
);
create index node_credential_usage on node_credential_refs(credential_id);

insert into node_categories(id,name,builtin) values ('compute','计算资源',1),('iot','物联设备',1),('business','业务系统',1);
insert into node_types(id,name,category_id,builtin) values ('server','服务器','compute',1);
insert into node_type_versions(type_id,version,state) values ('server',1,'PUBLISHED');
insert into node_capabilities(id,version,name,state,direction,adapter,permission,batch,fields_json,builtin)
values ('server.exec',1,'执行命令','PUBLISHED','ACTION','SSH','OPERATOR',1,'[{"key":"command","label":"命令","type":"text","required":true},{"key":"timeoutSeconds","label":"超时","type":"integer","min":1,"max":3600,"unit":"秒","default":60}]',1);
insert into node_type_capabilities(type_id,type_version,capability_id,capability_version,position)
values ('server',1,'server.exec',1,0);

insert into nodes(id,server_id,type_id,type_version,name,description,tags_json,state,created_at,updated_at)
select id,id,'server',1,name,description,tags_json,case when is_active=1 then 'ACTIVE' else 'REMOVED' end,created_at,updated_at from servers;
-- Declaring an adapter does not grant a user command permission, SSH trust,
-- automatic execution or an exception to production protection.
insert into node_bindings(node_id,capability_id,capability_version)
select id,'server.exec',1 from servers;

alter table server_groups add column revision bigint not null default 1;
alter table server_groups add column member_revision bigint not null default 1;
create table node_group_members (
    group_id text not null references server_groups(id) on delete cascade,
    node_id text not null references nodes(id) on delete cascade,
    created_at bigint not null, sort_order integer not null default 0,
    primary key(group_id,node_id)
);
create index node_member_groups on node_group_members(node_id,group_id);
create index node_member_order on node_group_members(group_id,sort_order,created_at,node_id);
insert into node_group_members(group_id,node_id,created_at,sort_order)
select m.group_id,m.server_id,m.created_at,m.sort_order from server_group_members m
join nodes n on n.id=m.server_id where n.state<>'REMOVED';
drop table server_group_members;

-- Keep legacy SQL readers on the complete server-only projection. An empty
-- projection must never be interpreted as a valid execution target.
create view server_group_members as
select m.group_id,m.node_id as server_id,m.created_at,m.sort_order
from node_group_members m
where exists (select 1 from nodes n where n.id=m.node_id and n.type_id='server')
and not exists (select 1 from node_group_members x join nodes n on x.node_id=n.id
                where x.group_id=m.group_id and n.type_id<>'server');
