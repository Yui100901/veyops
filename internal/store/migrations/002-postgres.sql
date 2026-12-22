create function node_server_sync() returns trigger language plpgsql as $sync$
begin
    if TG_OP='INSERT' then
        insert into nodes(id,server_id,type_id,type_version,name,description,tags_json,state,created_at,updated_at)
        values(new.id,new.id,'server',1,new.name,new.description,new.tags_json,case when new.is_active=1 then 'ACTIVE' else 'REMOVED' end,new.created_at,new.updated_at);
        insert into node_bindings(node_id,capability_id,capability_version) values(new.id,'server.exec',1);
    else
        update nodes set name=new.name,description=new.description,tags_json=new.tags_json,
        state=case when new.is_active=0 then 'REMOVED' when old.is_active=0 then 'ACTIVE' else state end,
        updated_at=new.updated_at,revision=revision+1 where server_id=new.id;
    end if;
    return new;
end
$sync$;
create trigger node_register_server after insert on servers for each row execute function node_server_sync();
create trigger node_sync_server after update of name,description,tags_json,is_active,host,port,username,credential_id,host_key_fingerprint,docker_socket_path,automatic_execution_credential_nonce on servers for each row execute function node_server_sync();
alter view server_group_members set (check_option=local);
