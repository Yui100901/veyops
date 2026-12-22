insert into users(id,username,password_hash,role,created_at,updated_at) values ('user','tester','fixture','ADMIN',10,10);
insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at)
values ('ssh','fixture','SSH_KEY','test','original','tag','user',10,10);
insert into servers(id,name,host,username,credential_id,host_key_fingerprint,automatic_execution_credential_nonce,is_active,created_at,updated_at)
values ('a','Web-01','fixture-a','ops','ssh','accepted','original',1,11,15),
       ('b','Web-02','fixture-b','ops','ssh','accepted',null,1,12,16),
       ('c','Retired','fixture-c','ops','ssh','accepted',null,0,13,17);
insert into server_groups(id,name,description,created_at)
values ('g','Web 集群','old',18),('h','跨组','second',19),('empty','空组','empty',20);
insert into server_group_members(group_id,server_id,sort_order,created_at)
values ('g','b',0,21),('g','a',1,22),('g','c',2,23),('h','a',0,24);
insert into configuration_baselines(group_id,version,current_version,baseline_json) values ('g',4,1,'{"referenceServerId":"a"}');
insert into tasks(id,task_type,status,created_by,payload_json,created_at,updated_at)
values ('task','COMMAND','SUCCESS','user','{"frozen":["a","c"]}',25,26);
insert into task_targets(id,task_id,server_id,server_name_snapshot,host_snapshot,credential_id_snapshot,fingerprint_snapshot,status)
values ('old','task','c','Before removal','fixture-c','ssh','accepted','SUCCESS');
insert into ai_action_proposals(id,created_by,action_type,payload_json,preview_json,risk_level,status,expires_at,confirmed_by,task_id,created_at)
values ('approval','user','COMMAND','{}','{}','HIGH','CONFIRMED',27,'user','task',25);
insert into operation_schedules(id,name,owner_id,kind,source_id,source_version,config_json,approved_targets_json,status,next_run_at,created_at,updated_at)
values ('schedule','original','user','PLAN','plan',1,'{"groupIds":["g"]}','["b","a"]','ACTIVE',123,11,12);
