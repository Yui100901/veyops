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

func TestAgentPolicyManagement(t *testing.T) {
	db, err := store.Open(t.Context(), "sqlite", filepath.Join(t.TempDir(), "policies.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	modules, err := Modules("agent-policies")
	if err != nil {
		t.Fatal(err)
	}
	New(db, false).Register(router, modules, "test")
	put := func(stmt string, args ...any) {
		t.Helper()
		if _, err := db.Exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := uuid.NewString()
	token := strings.Repeat("a", 64)
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','user','x','ADMIN',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'p','p','u',0,0)", project)
	call := func(method, path string, body object, status int) object {
		t.Helper()
		req := httptest.NewRequest(method, prefix+path, strings.NewReader(encode(body)))
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		var response struct{ Data object }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.Data
	}
	policies := "ai/policies"
	if call("GET", policies, nil, 200)["systemConfigured"] != false {
		t.Fatal("unexpected system policy")
	}
	call("PATCH", policies, object{"mode": "FULL_CONTROL"}, 400)
	call("PATCH", policies, object{"mode": "READ_ONLY", "actionRules": []object{{"action": "open_pull_request", "effect": "DENY", "minimumTargets": 2}}}, 400)
	call("PATCH", policies, object{"mode": "READ_ONLY"}, 200)
	call("PATCH", policies, object{"projectId": project, "mode": "CONFIRM", "actionRules": []object{{"action": "execute_command", "effect": "DENY"}}}, 200)
	updated := call("PATCH", policies, object{"projectId": project, "mode": "CONFIRM", "serverIds": []string{}}, 200)
	scope := obj(items(updated["projects"])[0])
	if len(items(scope["actionRules"])) != 1 || encode(scope["serverIds"]) != "[]" {
		t.Fatal(scope)
	}
	put("update users set role='OPERATOR' where id='u'")
	call("PATCH", policies, object{"mode": "CONFIRM"}, 403)
	call("DELETE", policies+"/projects/"+project, nil, 403)
	put("update users set role='ADMIN' where id='u'")
	reset := call("DELETE", policies+"/projects/"+project, nil, 200)
	if len(items(reset["projects"])) != 0 || obj(reset["system"])["mode"] != "READ_ONLY" {
		t.Fatal(reset)
	}
	var audits int
	if err := db.QueryRow("select count(*) from audit_logs where resource_type='ai_policy' and user_id='u'").Scan(&audits); err != nil || audits != 4 {
		t.Fatal(audits, err)
	}
}
