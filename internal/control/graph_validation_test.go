package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestNativePublicationResources(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		db, err := store.Open(t.Context(), driver, location, false)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err = db.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		api := New(db, false)
		router := chi.NewRouter()
		api.Register(router, map[string]bool{"execution-graphs": true}, "test")
		q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
		put := func(sql string, args ...any) {
			t.Helper()
			if _, err := q.exec(sql, args...); err != nil {
				t.Fatal(err)
			}
		}
		project, other, host, credential := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		service, alternate, env, registry := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		repoA, repoB, file, image, fixed := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		token := strings.Repeat("z", 64)
		put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','editor','x','OPERATOR',0,0)")
		put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'project','project','u',0,0),(?,'other','other','u',0,0)", project, other)
		put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','private-credential','a','a','u',0,0)", credential)
		put("insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'sample','fixture.invalid','sample',?,'verified',0,0)", host, credential)
		put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'app','app',0,0),(?,?,'alt','alt',0,0)", service, project, alternate, project)
		put("insert into project_environment_sets(id,project_id,name,created_at,updated_at) values(?,?,'env',0,0)", env, project)
		put("insert into registries(id,name,registry_url,created_at) values(?,'image','https://fixture.invalid',0)", registry)
		put("insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'repoA','https://fixture.invalid/app.git',0,0),(?,?,'repoB','https://fixture.invalid/repo.git',0,0)", repoA, project, repoB, project)
		put("insert into project_artifact_definitions(id,project_id,slug,kind,description,relative_path,created_at,updated_at) values(?,?,'app','FILE','','app.tar',0,0),(?,?,'docker-app','DOCKER_IMAGE','',null,0,0)", file, project, image, project)
		put("insert into project_artifact_definition_services(artifact_definition_id,service_id) values(?,?)", file, service)
		put("insert into artifacts(id,project_id,service_id,artifact_definition_id,artifact_type,storage_type,storage_key,created_at) values(?,?,?,?,'FILE','LOCAL_FILE','local',0)", fixed, project, service, file)
		execution := object{"serverIds": []any{host}}
		sources := []any{object{"id": "app", "repositoryId": repoA}, object{"id": "repo", "repositoryId": repoB}}
		release := object{"serviceId": service}
		input := object{"artifactDefinitionId": file, "source": "FIXED", "artifactId": fixed}
		output := object{"artifactDefinitionId": image, "pushRegistryId": registry, "pushRepository": "example/app", "buildNodeId": "build"}
		config := object{"execution": execution, "sources": sources, "release": release, "artifacts": []any{input}, "environmentEntries": []any{object{"kind": "SET", "environmentSetId": env}, object{"kind": "VARIABLE", "key": "VALUE", "credentialId": credential}}}
		nodes := []any{
			object{"id": "start", "name": "Start", "type": "START", "start": config},
			object{"id": "checkout", "name": "Checkout", "type": "CHECKOUT"},
			object{"id": "build", "name": "Build", "type": "FUNCTION", "operation": "BUILD", "build": object{"dockerfilePath": "Dockerfile"}},
			object{"id": "end", "name": "Finish", "type": "END", "finish": object{"artifacts": []any{output}}},
		}
		edges := []any{object{"from": "start", "to": "checkout"}, object{"from": "checkout", "to": "build"}, object{"from": "build", "to": "end"}}
		definition := object{"canvas": object{"model": "FLOW_V2", "nodes": nodes, "edges": edges, "templates": []any{}, "endpoints": []any{object{"startId": "start", "endId": "end"}}}, "flows": []any{object{"id": "forged"}}}
		put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g',?,1,?,0,0)", project, encode(definition))
		call := func(path string, body object, status int) object {
			t.Helper()
			req := httptest.NewRequestWithContext(t.Context(), "POST", prefix+"projects/"+project+"/execution-graph/"+path, strings.NewReader(encode(body)))
			req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != status || strings.Contains(w.Body.String(), "private-credential") {
				t.Fatalf("%s got %d, want %d: %s", path, w.Code, status, w.Body.String())
			}
			var response object
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			return response
		}
		check := func(want ...string) {
			t.Helper()
			result := call("validate", object{"definition": definition}, 201)
			issues := items(at(result, "data", "issues"))
			if issues == nil || len(issues) != len(want) {
				t.Fatalf("expected issues %v, got %v", want, result)
			}
			for i, id := range want {
				if at(issues[i], "fieldId") != id {
					t.Fatalf("expected %s, got %v", id, issues[i])
				}
			}
		}
		check()
		config["parameters"] = []any{object{"key": "FLAG", "kind": "BOOLEAN", "defaultValue": false}}
		check()
		config["parameters"] = []any{object{"key": "VALUE", "kind": "TEXT", "useVariable": true}}
		check("start.parameters")
		delete(config, "parameters")
		input["source"] = "RUN_PARAMETER"
		delete(input, "artifactId")
		input["defaultArtifactId"] = fixed
		check()
		input["defaultArtifactId"] = uuid.NewString()
		check("start.artifacts.0.defaultArtifactId")
		delete(input, "defaultArtifactId")
		input["source"], input["artifactId"] = "FIXED", fixed
		revision := object{"expectedRevision": 1}
		// Both the interactive validator and the locked writer must reject
		// malformed fields, even if an attacker supplies a separate projection.
		invalid := func() {
			t.Helper()
			call("validate", object{"definition": definition}, 400)
			put("update execution_graphs set draft_json=? where id='g'", encode(definition))
			call("_publication-fields", revision, 400)
			call("publish", revision, 400)
		}
		execution["ServerIds"] = []any{uuid.NewString()}
		invalid()
		delete(execution, "ServerIds")
		canvas := obj(definition["canvas"])
		canvas["edges"] = nil
		invalid()
		canvas["edges"] = edges
		put("update execution_graphs set draft_json=? where id='g'", encode(definition))
		call("_publication-fields", revision, 201)
		put("update credentials set status='DISABLED' where id=?", credential)
		check("start.execution.serverId")
		for _, endpoint := range []string{"_publication-fields", "publish"} {
			result := call(endpoint, revision, 400)
			if at(result, "error", "planIssue", "fieldId") != "start.execution.serverId" {
				t.Fatal(result)
			}
		}
		put("update credentials set status='ACTIVE' where id=?", credential)
		put("update repositories set clone_url='https://fixture.invalid/group/%41pp.git' where id=?", repoB)
		check("start.sources.app.repositoryId", "start.sources.repo.repositoryId")
		put("update repositories set clone_url='https://fixture.invalid/group/a%2fb.git' where id=?", repoB)
		check("start.sources.repo.repositoryId")
		put("update repositories set clone_url='https://fixture.invalid/other.git', project_id=? where id=?", other, repoB)
		check("start.sources.repo.repositoryId")
		put("update repositories set project_id=? where id=?", project, repoB)
		release["serviceId"] = alternate
		check("start.artifacts.0.artifactDefinitionId")
		release["serviceId"] = service
		put("update artifacts set pruned_at=1 where id=?", fixed)
		check("start.artifacts.0.artifactId")
		put("update artifacts set pruned_at=null where id=?", fixed)
		put("update project_environment_sets set archived_at=10 where id=?", env)
		check("start.environmentEntries.0.environmentSetId")
		put("update project_environment_sets set archived_at=null where id=?", env)
		output["pushRegistryId"] = uuid.NewString()
		check("finish.artifacts.0.pushRegistryId")
		output["pushRegistryId"] = registry
		check()
		call("publish", revision, 201)
		var snapshot string
		if err := q.row("select definition_json from execution_graph_versions where graph_id='g' and version=1").Scan(&snapshot); err != nil || strings.Contains(snapshot, "forged") {
			t.Fatal(snapshot, err)
		}
		put("update services set archived_at=10 where id=?", service)
		call("versions/1/_restore-fields", revision, 400)
		call("versions/1/restore", revision, 400)
		put("update services set archived_at=null where id=?", service)
		put("insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at) values('trigger',?,'start',1,'auto','API','{}',1,'u',0,0)", project)
		diagnostic := call("validate", object{"definition": definition}, 201)
		issues := items(at(diagnostic, "data", "issues"))
		if len(issues) != 1 || at(issues[0], "flowId") != "start" || !strings.Contains(field(obj(issues[0]), "message"), "触发器") {
			t.Fatal(diagnostic)
		}
		put("update execution_graph_triggers set enabled=0 where id='trigger'")
		call("versions/1/restore", revision, 201)
		testPublicationRules(t, q, project, call)
	})
}
