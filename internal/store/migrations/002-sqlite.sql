create trigger node_register_server after insert on servers begin
    insert into nodes(id,server_id,type_id,type_version,name,description,tags_json,state,created_at,updated_at)
    values(new.id,new.id,'server',1,new.name,new.description,new.tags_json,case when new.is_active=1 then 'ACTIVE' else 'REMOVED' end,new.created_at,new.updated_at);
    insert into node_bindings(node_id,capability_id,capability_version) values(new.id,'server.exec',1);
end;
create trigger node_sync_server after update of name,description,tags_json,is_active,host,port,username,credential_id,host_key_fingerprint,docker_socket_path,automatic_execution_credential_nonce on servers begin
    update nodes set name=new.name,description=new.description,tags_json=new.tags_json,
    state=case when new.is_active=0 then 'REMOVED' when old.is_active=0 then 'ACTIVE' else state end,
    updated_at=new.updated_at,revision=revision+1 where server_id=new.id;
end;

create trigger node_legacy_member_insert instead of insert on server_group_members begin
    select case when not exists (select 1 from nodes where id=new.server_id and type_id='server' and state<>'REMOVED')
        or exists(select 1 from node_group_members m join nodes n on n.id=m.node_id where m.group_id=new.group_id and n.type_id<>'server')
        then raise(abort,'Invalid server group') end;
    insert into node_group_members(group_id,node_id,created_at,sort_order)
    values(new.group_id,new.server_id,new.created_at,coalesce(new.sort_order,0));
end;
create trigger node_legacy_member_delete instead of delete on server_group_members begin
    delete from node_group_members where group_id=old.group_id and node_id=old.server_id;
end;
