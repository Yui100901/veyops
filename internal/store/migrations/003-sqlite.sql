drop trigger node_sync_server;
create trigger node_sync_server after update of name,description,tags_json,is_active,host,port,username,credential_id,host_key_fingerprint,docker_socket_path,automatic_execution_credential_nonce on servers begin
    update nodes set name=new.name,description=new.description,tags_json=new.tags_json,
    state=case when new.is_active=0 and old.is_active=1 then 'REMOVED' when new.is_active=1 and old.is_active=0 then 'ACTIVE' else state end,
    updated_at=new.updated_at,revision=revision+1 where server_id=new.id;
end;
