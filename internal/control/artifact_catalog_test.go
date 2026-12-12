package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestArtifactCatalog(t *testing.T) {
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
		r := chi.NewRouter()
		api.Register(r, map[string]bool{"settings": true}, "test")
		q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
		put := func(stmt string, args ...any) {
			t.Helper()
			if _, err := q.exec(stmt, args...); err != nil {
				t.Fatal(err)
			}
		}
		token := strings.Repeat("a", 64)
		put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','reader','x','VIEWER',0,0)")
		put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
		read := func(path string, status int) any {
			t.Helper()
			req := httptest.NewRequestWithContext(t.Context(), "GET", prefix+"artifacts"+path, nil)
			req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != status || strings.Contains(w.Body.String(), "private-value") {
				t.Fatalf("artifacts%s: %d %s", path, w.Code, w.Body.String())
			}
			var result object
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			return result["data"]
		}
		project, producer, destination, def := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'test','test','u',0,0)", project)
		for _, svc := range []string{producer, destination, deliveryexec.GraphScopeID("unscoped-artifacts", project)} {
			put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,?,?,0,0)", svc, project, svc, svc)
		}
		put("insert into project_artifact_definitions(id,project_id,name,slug,kind,description,created_at,updated_at) values(?,?,'Workspace','build','DIRECTORY','',0,0)", def, project)
		put("insert into project_artifact_definition_services(artifact_definition_id,service_id) values(?,?)", def, destination)
		flow, host, set, repo := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		put("insert into servers(id,name,host,username,created_at,updated_at) values(?,'host','fixture.invalid','user',0,0)", host)
		put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g',?,1,'{}',0,0)", project)
		put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,'{}',0,'u')")
		inputs := object{"trigger": object{"eventId": "event", "secret": "private-value", "triggeredAt": 7}, "environmentSet": object{"id": set, "revision": 2, "name": "dev", "variables": "private-value"}}
		put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at)
			values(?,?,'g',1,'f','Release!%_','u','key','h','h',?,'SUCCESS',1)`, flow, project, encode(inputs))
		put("insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log) values('node',?,'build','Build','SHELL',0,'SUCCESS','')", flow)
		logical, temporary := uuid.NewString(), uuid.NewString()
		newer, older := "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000001"
		sha := strings.Repeat("a", 64)
		physical := object{"kind": "DIRECTORY", "location": "SERVER_PATH", "serverId": host, "sha256": sha, "sizeBytes": 0, "hostKeyFingerprint": "private-value", "ownerToken": "private-value",
			"collection": "WORK_DIRECTORY", "sourceRelativePath": ".", "snapshotMode": "FULL", "snapshotRunId": flow}
		const add = `insert into artifacts(id,project_id,service_id,artifact_definition_id,logical_artifact_id,graph_run_id,graph_node_run_id,server_id,environment_set_id,
			artifact_type,artifact_kind,storage_type,storage_key,physical_json,source_commit,source_manifest,created_at)
			values(?,?,?,?,?,?,'node',?,?,'FILE','DIRECTORY','REMOTE_FILE','dir',?,'abcdef',1,?)`
		for _, id := range []string{newer, older, temporary} {
			put(add, id, project, producer, def, logical, flow, host, set, encode(physical), 1)
		}
		put("update artifacts set temporary_root_id=? where id=?", flow, temporary)
		put("insert into artifact_sources(artifact_id,position,repository_id,commit_sha,git_ref) values(?,2,?,'def','main')", newer, uuid.NewString())
		put("insert into artifact_sources(artifact_id,position,repository_id,commit_sha,git_ref,commit_subject,workspace_run_id,workspace_node_run_id,path) values(?,1,?,'abc','dev','change',?,'node','src')", newer, repo, flow)
		list := "?projectId=" + project + "&graphRunId=" + flow + "&artifactDefinitionId=" + def + "&serviceId=" + destination + "&serverId=" + host + "&environmentSetId=" + set + "&kind=DIRECTORY&verificationStatus=NOT_CHECKED&q=RELEASE!%25_"
		rows := items(read(list, 200))
		if len(rows) != 2 || at(rows[0], "id") != newer || at(rows[1], "id") != older || encode(at(rows[1], "sources")) != "[]" {
			t.Fatal(rows)
		}
		v := obj(rows[0])
		if v["displayName"] != "Workspace" || v["workspaceReusable"] != true || v["namedInputAvailable"] != true || v["deployable"] != false || v["graphNodeName"] != "Build" ||
			at(v, "environmentSet", "revision") != float64(2) || at(v, "sourceEvent", "eventId") != "event" || v["verificationStatus"] != "NOT_CHECKED" {
			t.Fatal(v)
		}
		sources := items(v["sources"])
		if len(sources) != 2 || at(sources[0], "repositoryId") != repo || at(sources[0], "workspace", "nodeRunId") != "node" || at(sources[1], "ref") != "main" {
			t.Fatal(sources)
		}
		if len(items(read(list+"&repositoryId="+repo+"&ref=dev&commitSha=AB", 200))) != 1 ||
			len(items(read(list+"&repositoryId="+repo+"&ref=main", 200))) != 0 || len(items(read("?serviceId="+producer, 200))) != 0 {
			t.Fatal("artifact source or destination filtering")
		}
		for _, id := range []string{newer, logical, temporary} {
			detail := obj(read("/"+id, 200))
			if detail["artifactId"] != logical || len(items(detail["instances"])) != 3 {
				t.Fatal(detail)
			}
		}
		for _, bad := range []string{
			"/invalid", "?cursor=" + uuid.NewString(), "?recordId=bad", "?limit=201", "?limit=1&limit=2",
			"?ref=" + strings.Repeat("a", 301), "?unclassified=false", "?purpose=WORKSPACE", "?definitions=" + def,
			"/choices?purpose=NAMED", "/choices?projectId=" + project, "/choices?projectId=" + project + "&purpose=OTHER",
		} {
			read(bad, 400)
		}
		read("/"+uuid.NewString(), 404)
		choice := "/choices" + list + "&limit=1&purpose="
		page := obj(read(choice+"NAMED", 200))
		if page["nextCursor"] != newer || len(items(page["items"])) != 1 {
			t.Fatal(page)
		}
		page = obj(read(choice+"NAMED&cursor="+newer, 200))
		if page["nextCursor"] != nil || len(items(page["items"])) != 1 || at(items(page["items"])[0], "id") != older {
			t.Fatal(page)
		}
		// The first SQL page passes the coarse filters but every snapshot is partial.
		physical["snapshotMode"] = "FILTERED"
		for i := range 200 {
			put(add, uuid.NewString(), project, producer, def, uuid.NewString(), flow, host, set, encode(physical), i+2)
		}
		put("update artifacts set verification_status='CHANGED' where id=?", newer)
		page = obj(read(choice+"WORKSPACE", 200))
		if page["nextCursor"] != nil || len(items(page["items"])) != 1 || at(items(page["items"])[0], "id") != older {
			t.Fatal(page)
		}
		if len(items(read(list, 200))) != 200 {
			t.Fatal("default list limit")
		}

		env, task, run, image, file := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		payload := object{
			"strategy": "PARALLEL", "targets": []object{{"id": host, "password": "private-value"}},
			"pipeline": object{"definition": object{
				"repoPath":  "src",
				"artifacts": []object{{"name": "app", "composeFilePath": "compose.yml", "imageReference": "app:v1"}},
			}},
		}
		put("insert into environments(id,project_id,name,slug,created_at,updated_at) values(?,?,'dev','dev',0,0)", env, project)
		put("insert into pipelines(id,project_id,service_id,name,created_at,updated_at) values('p',?,?,'build',0,0)", project, producer)
		put("insert into pipeline_versions(id,pipeline_id,version,definition_json,created_by,created_at) values('ver','p',2,'{}','u',0)")
		put("insert into tasks(id,task_type,status,created_by,payload_json,created_at,updated_at) values(?,'PIPELINE','PARTIAL_FAILED','u',?,0,0)", task, encode(payload))
		put("insert into pipeline_runs(id,task_id,pipeline_id,pipeline_version_id,project_id,service_id,environment_id,git_ref,commit_sha,build_location_snapshot,artifact_type_snapshot,created_at) values(?,?,'p','ver',?,?,?,'main','abc','MANAGER','FILE',0)", run, task, project, producer, env)
		external := object{"kind": "DOCKER_IMAGE", "location": "DOCKER_ENGINE", "owner": "EXTERNAL", "serverId": host, "imageId": "sha256:" + sha, "imageReference": "app:v1", "engineId": "engine", "platform": "linux/amd64", "hostKeyFingerprint": "private-value"}
		put(`insert into artifacts(id,project_id,service_id,pipeline_run_id,graph_run_id,server_id,artifact_type,artifact_name,storage_type,storage_key,physical_json,image_digest,compose_yaml,compose_checksum,created_at)
			values(?,?,?,?,?,?,'DOCKER_IMAGE','app','REMOTE_IMAGE','app:v1',?,?,'private-value',?,2)`, image, project, producer, run, flow, host, encode(external), "sha256:"+sha, sha)
		put(`insert into artifacts(id,project_id,service_id,pipeline_run_id,artifact_type,storage_type,storage_key,checksum,size_bytes,source_commit,created_at)
			values(?,?,?,?,'FILE','LOCAL_FILE',?,?,7,'abcdef',1)`, file, project, producer, run, "C:\\old\\"+file+".tar.gz", sha)
		scope := "?projectId=" + project + "&serviceId=" + producer + "&pipelineRunId=" + run + "&taskId=" + task + "&environmentId=" + env + "&unclassified=true"
		page = obj(read("/choices"+scope+"&purpose=DEPLOY", 200))
		choices := items(page["items"])
		if len(choices) != 2 || at(choices[0], "imageOrigin") != "REGISTERED_IMAGE" || at(choices[0], "imageId") != "sha256:"+sha || at(choices[0], "imageDigest") != nil ||
			at(choices[0], "composeTemplate", "path") != "src/compose.yml" || encode(at(choices[0], "targetSelection", "serverIds")) != encode([]string{host}) || at(choices[1], "downloadAvailable") != true {
			t.Fatal(page)
		}
		if rows := items(read("?commit=ABC", 200)); len(rows) != 2 {
			t.Fatal("legacy commit fallback must not match a recorded but empty manifest", len(rows))
		}
		put("update artifacts set service_id=? where id=?", deliveryexec.GraphScopeID("unscoped-artifacts", project), file)
		if rows := items(read("?recordId="+file, 200)); len(rows) != 1 || at(rows[0], "serviceId") != nil || at(rows[0], "deployable") != false {
			t.Fatal(rows)
		}
		put("update artifacts set compose_yaml=? where id=?", strings.Repeat("文", 90000), image)
		if len(items(at(read("/choices"+scope+"&purpose=DEPLOY", 200), "items"))) != 0 {
			t.Fatal("oversized compose was selectable")
		}
		// An archived Compose template permits a registry image even after its local
		// archive has been pruned. The picker still excludes pruned instances.
		linked := uuid.NewString()
		payload["simplifiedAction"] = object{"plan": object{
			"finish":           object{"images": []object{{"name": "app", "reference": "app:v2"}}},
			"release":          object{"image": object{"name": "app"}, "composeArtifactDefinitionId": linked},
			"composeArtifacts": object{linked: object{"relativePath": "env/deploy.yml"}},
		}}
		delete(payload, "targets")
		put("update tasks set payload_json=? where id=?", encode(payload), task)
		put("update pipeline_runs set target_selection_json=? where id=?", encode(object{"serverIds": []string{host}, "groupIds": []string{}}), run)
		put("update artifacts set compose_artifact_id=?,compose_yaml='services: {}',storage_type='REGISTRY_IMAGE',storage_key=?,pruned_at=3 where id=?", file, "reg/app@sha256:"+sha, image)
		release := obj(items(at(read("/"+image, 200), "instances"))[0])
		if release["deployable"] != true || release["sourceImageReference"] != "app:v2" || at(release, "composeTemplate", "path") != "env/deploy.yml" ||
			at(release, "composeTemplate", "artifactId") != file || encode(at(release, "targetSelection", "serverIds")) != encode([]string{host}) {
			t.Fatal(release)
		}
		if len(items(at(read("/choices"+scope+"&purpose=DEPLOY", 200), "items"))) != 0 {
			t.Fatal("pruned registry image was selectable")
		}
		put("update auth_sessions set revoked_at=1")
		read("", 401)
	})
}
