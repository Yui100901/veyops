package control

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestArtifactCleanupPreview(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		db, err := store.Open(t.Context(), driver, location, false)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		api := New(db, false)
		router := chi.NewRouter()
		api.Register(router, map[string]bool{"settings": true}, "test")
		q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
		put := func(sql string, args ...any) {
			t.Helper()
			if _, err := q.exec(sql, args...); err != nil {
				t.Fatal(err)
			}
		}
		token := strings.Repeat("a", 64)
		put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','admin','x','ADMIN',0,0)")
		put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','test','test','u',0,0)")
		put("insert into services(id,project_id,name,slug,created_at,updated_at) values('s','p','test','test',0,0)")
		put("insert into servers(id,name,host,username,created_at,updated_at) values('host','host','fixture.invalid','user',0,0)")
		call := func(body object, status int) object {
			t.Helper()
			req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+"artifact-retention/preview", strings.NewReader(encode(body)))
			req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != status || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "hidden") {
				t.Fatalf("preview returned %d, want %d: %s", w.Code, status, w.Body.String())
			}
			var result struct{ Data object }
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			return result.Data
		}
		id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
		logical, first, second, external, archive := id(1), id(2), id(3), id(4), id(5)
		ref := func(id string) object { return object{"artifactId": id} }
		preview := func(refs ...object) object {
			t.Helper()
			return call(object{"artifacts": refs}, 201)
		}
		check := func(plan object, instance, action string, eligible bool, reason string) object {
			t.Helper()
			row := findObject(items(plan["instances"]), "instanceId", instance)
			_, hasReason := row["reason"]
			if row == nil || row["action"] != action || row["eligible"] != eligible || field(row, "reason") != reason || hasReason != (reason != "") {
				t.Fatalf("%s: want %s eligible=%t reason=%q, got %v", instance, action, eligible, reason, plan)
			}
			return row
		}
		// Preserve the exact stored bytes, including the space, HTML characters and
		// U+2028. The expected SHA-256 values were produced by 4757176's Nest
		// ArtifactCleanupService.preview with JSON.stringify.
		const path = "/srv/产物<&>\u2028文件"
		const physical = `{"location":"SERVER_PATH", "owner":"MANAGED","path":"` + path + `","hostKeyFingerprint":"hidden","ownerToken":"secret"}`
		for _, instance := range []string{second, first} {
			put(`insert into artifacts(id,logical_artifact_id,project_id,service_id,artifact_type,storage_type,storage_key,physical_key,physical_json,server_id,created_at)
				values(?,?,'p','s','FILE','REMOTE_FILE','path','shared',?,'host',0)`, instance, logical, physical)
		}
		put("insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,created_at) values(?,'p','s','FILE','REMOTE_FILE','external',0)", external)
		key := archive + ".tar.gz"
		put("insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,checksum,created_at) values(?,'p','s','FILE','LOCAL_FILE',?,?,0)", archive, `C:\old\`+key, strings.Repeat("a", 64))
		plan := preview(ref(archive), ref(external), ref(logical), ref(first))
		rows := items(plan["instances"])
		if plan["planDigest"] != "b56f78382c1851f1f203fa543aa79513b99454907347b97f2cb9c69af593ee9b" || plan["eligibleCount"] != float64(4) || len(rows) != 4 {
			t.Fatal(plan)
		}
		for i, instance := range []string{first, second, external, archive} {
			if at(rows[i], "instanceId") != instance || at(rows[i], "status") != "ACTIVE" {
				t.Fatal(rows)
			}
		}
		for _, instance := range []string{first, second} {
			row := check(plan, instance, "REMOVE", true, "")
			if row["artifactId"] != logical || row["path"] != path || row["location"] != "SERVER_PATH" || row["serverId"] != "host" || row["ownership"] != "MANAGED" {
				t.Fatal(row)
			}
		}
		check(plan, external, "DETACH", true, "只解除外部引用")
		file := check(plan, archive, "REMOVE", true, "")
		if _, ok := file["path"]; ok || file["location"] != "BUILDER_PATH" || file["ownership"] != "MANAGED" || file["serverId"] != nil {
			t.Fatal(file)
		}
		one := object{"artifactId": logical, "instanceId": first}
		plan = preview(one, one)
		if len(items(plan["instances"])) != 1 || plan["planDigest"] != "a9436edea015283322b4a9d4b4e3ab6f262b64ef534878bc0fdaca5cffd0b9d8" {
			t.Fatal(plan)
		}
		check(plan, first, "DETACH", true, "共享实物将保留")
		put("update artifacts set pinned_at=1 where id=?", second)
		plan = preview(ref(logical))
		check(plan, first, "DETACH", true, "共享实物将保留")
		check(plan, second, "DETACH", false, "实例已固定保留")
		if plan["eligibleCount"] != float64(1) {
			t.Fatal(plan)
		}
		put("update artifacts set pinned_at=null,lifecycle_state='CLEANING' where id=?", second)
		plan = preview(ref(logical))
		check(plan, first, "DETACH", false, "共享实物正在清理")
		check(plan, second, "DETACH", false, "实例已清理或正在处理")
		put("update artifacts set lifecycle_state='DELETED' where id=?", second)
		check(preview(one), first, "REMOVE", true, "")
		put("update artifacts set physical_key=null where id=?", first)
		check(preview(one), first, "REMOVE", false, "缺少可核对的实物身份")
		put("update artifacts set physical_key='shared' where id=?", first)

		// Historical Windows and POSIX storage paths can alias the same file.
		peer := uuid.NewString()
		put("insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,created_at) values(?,'p','s','FILE','LOCAL_FILE',?,0)", peer, "/var/artifacts/"+key)
		check(preview(ref(archive)), archive, "DETACH", true, "共享实物将保留")
		check(preview(ref(archive), ref(peer)), archive, "REMOVE", true, "")
		put("update artifacts set archive_deleted_at=1 where id=?", peer)
		check(preview(ref(archive)), archive, "REMOVE", true, "")

		put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g','p',1,'{}',0,0)")
		put(`insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by)
			values('v','g',1,1,'{"flows":[{"id":"f","name":"flow","nodes":[]}]}',0,'u')`)
		for _, run := range []string{"root", "child", "grandchild"} {
			put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at)
				values(?,'p','g',1,'f','flow','u',?,'h','h','{}','SUCCESS',0)`, run, run)
		}
		put("update execution_flow_runs set parent_run_id='root' where id='child'")
		put("update execution_flow_runs set parent_run_id='child',status='NEEDS_ATTENTION' where id='grandchild'")
		put("update artifacts set temporary_root_id='root' where id=?", external)
		check(preview(ref(external)), external, "DETACH", false, "临时产物的根运行或子流仍在进行")
		put("update execution_flow_runs set status='SUCCESS' where id='grandchild'")
		check(preview(ref(external)), external, "DETACH", true, "只解除外部引用")
		snapshot := object{"children": object{"nested": object{"simplified": object{"workspaceSource": object{"artifactId": logical}}}}}
		put("update execution_flow_runs set status='WAITING',inputs_json=? where id='root'", encode(snapshot))
		put("update artifacts set graph_run_id='grandchild' where id=?", archive)
		plan = preview(one, ref(archive))
		check(plan, first, "DETACH", false, "已发布的图或在途运行引用了产物")
		check(plan, archive, "DETACH", false, "生产任务或所属执行流仍在进行")
		put("update execution_flow_runs set status='SUCCESS' where id='root'")
		check(preview(one), first, "REMOVE", true, "")

		start := object{"id": "start", "type": "START", "start": object{"release": object{"artifactId": first}}}
		flow := object{"id": "f", "name": "flow", "model": "FLOW_V2", "nodes": []object{start}}
		put(`insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by)
			values('published','g',2,2,?,1,'u')`, encode(object{"flows": []object{flow}}))
		check(preview(one), first, "DETACH", false, "已发布的图或在途运行引用了产物")
		put("update execution_graph_versions set retired_at=2 where id='published'")
		check(preview(one), first, "REMOVE", true, "")

		put("insert into environments(id,project_id,name,slug,created_at,updated_at) values('env','p','dev','dev',0,0)")
		put("insert into pipelines(id,project_id,service_id,name,created_at,updated_at) values('pipeline','p','s','build',0,0)")
		put("insert into pipeline_versions(id,pipeline_id,version,definition_json,created_by,created_at) values('version','pipeline',1,'{}','u',0)")
		payload := object{"pipeline": object{"deploymentArtifacts": []object{{"id": first}}}}
		put("insert into tasks(id,task_type,status,created_by,payload_json,created_at,updated_at) values('task','PIPELINE','CANCEL_REQUESTED','u',?,0,0)", encode(payload))
		put(`insert into pipeline_runs(id,task_id,pipeline_id,pipeline_version_id,project_id,service_id,environment_id,git_ref,commit_sha,build_location_snapshot,artifact_type_snapshot,created_at)
			values('run','task','pipeline','version','p','s','env','main','abc','MANAGER','FILE',0)`)
		put("update artifacts set pipeline_run_id='run' where id=?", archive)
		plan = preview(one, ref(archive))
		check(plan, first, "DETACH", false, "活动部署、回滚基线或执行任务引用了实例")
		check(plan, archive, "DETACH", false, "生产任务或所属执行流仍在进行")
		put("update tasks set status='SUCCESS' where id='task'")
		check(preview(ref(archive)), archive, "REMOVE", true, "")
		put("insert into task_targets(id,task_id,server_name_snapshot,host_snapshot) values('target','task','fixture','fixture')")
		put(`insert into deployment_records(id,pipeline_run_id,artifact_id,task_target_id,service_id,environment_id,status,health_status,compose_release_json)
			values('deployment','run',?,'target','s','env','SUCCESS','HEALTHY',?)`, archive, encode(object{"images": []object{{"artifactId": first}}}))
		plan = preview(one, ref(archive))
		for _, instance := range []string{first, archive} {
			check(plan, instance, "DETACH", false, "活动部署、回滚基线或执行任务引用了实例")
		}

		for _, bad := range []object{
			{}, {"artifacts": nil}, {"artifacts": []object{}}, {"artifacts": one}, {"artifacts": []any{nil}},
			{"artifacts": []object{ref("00000000-0000-9000-8000-000000000001")}},
			{"artifacts": []object{{"artifactId": logical, "instanceId": "00000000-0000-4000-6000-000000000001"}}},
			{"artifacts": []object{ref("invalid")}}, {"artifacts": []object{{"artifactId": logical, "instanceId": nil}}},
			{"artifacts": []object{{"artifactId": logical, "other": true}}}, {"artifacts": []object{one}, "confirmed": true},
		} {
			call(bad, 400)
		}
		call(object{"artifacts": []object{{"artifactId": logical, "instanceId": external}}}, 404)
		call(object{"artifacts": []object{one, ref(uuid.NewString())}}, 404)
		batch := make([]object, 51)
		for i := range batch {
			batch[i] = one
		}
		call(object{"artifacts": batch[:50]}, 201)
		call(object{"artifacts": batch}, 400)
		// Reference count and expanded instance count have independent limits.
		large := uuid.NewString()
		members := make([]string, 500)
		for i := range members {
			members[i] = uuid.NewString()
		}
		put(`with ids(value) as (`+q.listParam()+`)
			insert into artifacts(id,logical_artifact_id,project_id,service_id,artifact_type,storage_type,storage_key,created_at)
			select value,?,'p','s','FILE','REMOTE_FILE','external',0 from ids`, encode(members), large)
		plan = preview(ref(large))
		if len(items(plan["instances"])) != 500 || plan["eligibleCount"] != float64(500) {
			t.Fatal("expected 500 eligible instances", plan["eligibleCount"])
		}
		put("insert into artifacts(id,logical_artifact_id,project_id,service_id,artifact_type,storage_type,storage_key,created_at) values(?,?,'p','s','FILE','REMOTE_FILE','external',0)", uuid.NewString(), large)
		call(object{"artifacts": []object{ref(large)}}, 400)
		put("update users set role='OPERATOR' where id='u'")
		call(object{"artifacts": []object{one}}, 403)
		put("update auth_sessions set revoked_at=1")
		call(object{"artifacts": []object{one}}, 401)
		var writes int
		if err := q.row("select (select count(*) from artifact_cleanup_jobs)+(select count(*) from artifact_cleanup_items)+(select count(*) from audit_logs)").Scan(&writes); err != nil || writes != 0 {
			t.Fatal("preview must not submit jobs or record changes", writes, err)
		}
	})
}
