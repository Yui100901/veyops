package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestConfirmImageRebuild(t *testing.T) {
	db, err := store.Open(t.Context(), "sqlite", filepath.Join(t.TempDir(), "app.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	put := func(s string, args ...any) {
		t.Helper()
		if _, err := db.Exec(s, args...); err != nil {
			t.Fatal(err)
		}
	}
	project, svc, set := uuid.NewString(), uuid.NewString(), uuid.NewString()
	token := strings.Repeat("a", 64)
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','operator','x','OPERATOR',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('sess','u',?,?,0)", tokenHash(token), now()+600000)
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'test','test','u',0,0)", project)
	put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'test','test',0,0)", svc, project)
	put("insert into project_environment_sets(id,project_id,name,created_at,updated_at) values(?,?,'vars',0,0)", set, project)
	put("insert into project_environment_set_variables(id,environment_set_id,key,value_text,created_at,updated_at) values('var',?,'FLAG','value-only-for-engine',0,0)", set)
	makePreview := func() string {
		run := uuid.NewString()
		sha := strings.Repeat("b", 40)
		plan := object{"runId": run, "serviceId": svc, "projectId": project, "reference": "veyops-build/" + project + ":" + sha + "-" + run,
			"recipe":          object{"sources": []object{{"repositoryId": "repo", "commitSha": sha}}, "contextPath": ".", "dockerfile": "Dockerfile", "buildArgs": []object{{"name": "FLAG", "environmentSetId": set, "key": "FLAG", "revision": 1}}},
			"buildArgChanges": []object{{"kind": "ADDED", "name": "FLAG"}}}
		put("insert into image_rebuild_previews(id,project_id,user_id,expires_at,plan_json) values(?,?,'u',?,?)", run, project, now()+600000, encode(plan))
		return run
	}
	modules, err := Modules("image-rebuilds")
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	New(db, false).Register(r, modules, "test")
	submit := func(run, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", prefix+"projects/"+project+"/image-rebuilds/"+run+"/execute", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	run := makePreview()
	if w := submit(run, "{}"); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	accepted := `{"acceptBuildArgChanges":true}`
	put("update project_environment_sets set revision=2 where id=?", set)
	if w := submit(run, accepted); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	put("update project_environment_sets set revision=1 where id=?", set)
	receipts := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { receipts <- submit(run, accepted) }()
	}
	task := ""
	for range 2 {
		w := <-receipts
		var res struct {
			Data struct {
				TaskID string `json:"taskId"`
			}
		}
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Data.TaskID == "" || (task != "" && res.Data.TaskID != task) {
			t.Fatal(w.Code, w.Body.String())
		}
		task = res.Data.TaskID
	}
	put("delete from image_rebuild_previews where id=?", run)
	if w := submit(run, "{}"); w.Code != 201 || !strings.Contains(w.Body.String(), task) {
		t.Fatal(w.Code, w.Body.String())
	}
	var count int
	var payload string
	if err := db.QueryRow("select count(*),max(t.payload_json) from tasks t join pipeline_runs r on r.task_id=t.id where r.id=?", run).Scan(&count, &payload); err != nil || count != 1 || strings.Contains(payload, "value-only-for-engine") {
		t.Fatal("invalid queued run", count, err)
	}
	if err := db.QueryRow("select count(*) from audit_logs where action='image.rebuild.start' and resource_id=?", task).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
