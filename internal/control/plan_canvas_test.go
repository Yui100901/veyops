package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// The endpoint order is deliberately different from the order of the nodes.
// Nest chooses the first compiled endpoint when the caller omits entryStartId.
func canvasPlanInput() object {
	return object{"name": "维护方案", "canvas": object{
		"model":     "FLOW_V2",
		"templates": []any{},
		"nodes": []any{
			object{"id": "manual", "name": "手动", "type": "START"},
			object{"id": "daily", "name": "每天", "type": "START"},
			object{"id": "prepare", "name": "准备", "type": "FUNCTION", "operation": "SHELL", "shell": object{"command": "printf ready"}},
			object{"id": "done", "name": "结束", "type": "END"},
		},
		"edges": []any{
			object{"from": "daily", "to": "prepare"},
			object{"from": "manual", "to": "prepare"},
			object{"from": "prepare", "to": "done"},
		},
		"endpoints": []any{
			object{"startId": "daily", "endId": "done"},
			object{"startId": "manual", "endId": "done"},
		},
	}}
}

func TestNativeOperationPlanCanvas(t *testing.T) {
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
		api.Register(router, map[string]bool{"operation-plans": true, "operation-schedules": true}, "test")
		q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
		put := func(query string, args ...any) {
			t.Helper()
			if _, err := q.exec(query, args...); err != nil {
				t.Fatal(err)
			}
		}
		token := strings.Repeat("a", 64)
		put("insert into users(id,username,password_hash,role,created_at,updated_at) values('u','operator','x','OPERATOR',0,0)")
		put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('s','u',?,?,0)", tokenHash(token), now()+600000)

		const compilePath = "operation-plans/_compile"
		call := func(method, path string, body object, status int) object {
			t.Helper()
			req := httptest.NewRequestWithContext(t.Context(), method, prefix+path, strings.NewReader(encode(body)))
			if token != "" {
				req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != status || strings.Contains(w.Body.String(), "private-fixture") {
				t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body.String())
			}
			var response object
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			return response
		}
		compile := func(input object, entry string) {
			t.Helper()
			d := call("POST", compilePath, input, 201)
			if !reflect.DeepEqual(d, object{"data": object{"entryStartId": entry}}) {
				t.Fatal(d)
			}
		}
		input := canvasPlanInput()
		compile(input, "daily")
		input["entryStartId"] = "manual"
		compile(input, "manual")
		for _, id := range []any{"done", "prepare", "missing", "", false, object{}} {
			input["entryStartId"] = id
			call("POST", compilePath, input, 400)
		}
		for _, bad := range []any{false, "bad-id", "00000000-0000-9000-a000-000000000001"} {
			input = canvasPlanInput()
			input["projectId"] = bad
			call("POST", compilePath, input, 400)
		}
		call("POST", compilePath, object{"name": "单独步骤", "steps": []any{object{"name": "检查", "command": "true"}}}, 400)
		call("POST", compilePath, object{"name": "空画布", "canvas": nil}, 400)
		input = canvasPlanInput()
		input["steps"] = []any{object{"name": "混用", "command": "true"}}
		call("POST", compilePath, input, 400)
		input = canvasPlanInput()
		input["parameters"] = []any{object{"name": "OPT", "type": "NUMBER", "defaultValue": "1"}}
		call("POST", compilePath, input, 400)

		// Nest accepts null for optional flags. Its 1024-unit default-value
		// limit counts supplementary Unicode characters as two UTF-16 units.
		param := object{"name": "OPT", "type": "STRING", "required": nil, "defaultValue": strings.Repeat("🚀", 512)}
		input["parameters"] = []any{param}
		compile(input, "daily")
		param["defaultValue"] = strings.Repeat("🚀", 513)
		call("POST", compilePath, input, 400)

		for _, bad := range []func(object){
			func(c object) { delete(c, "model") },
			func(c object) { c["flows"] = []any{} },
			func(c object) { c["endpoints"] = []any{} },
			func(c object) { c["edges"] = items(c["edges"])[:2] },
			func(c object) { obj(items(c["nodes"])[1])["referenceName"] = "env" },
			func(c object) { obj(items(c["nodes"])[2])["operation"] = "UNKNOWN" },
			func(c object) { obj(items(c["nodes"])[2])["shell"] = object{"command": "echo api_key=private-fixture"} },
			func(c object) { obj(items(c["nodes"])[2])["shell"] = object{"command": "true", "timeout": "60"} },
		} {
			d := canvasPlanInput()
			bad(obj(d["canvas"]))
			call("POST", compilePath, d, 400)
			call("POST", "operation-plans", d, 400)
		}
		input = canvasPlanInput()
		obj(items(at(input, "canvas", "nodes"))[2])["shell"] = object{"command": "  "}
		failed := call("POST", compilePath, input, 400)
		if !reflect.DeepEqual(failed["error"], object{"code": "HTTP_400", "message": "「准备」 · 请填写执行命令"}) {
			t.Fatalf("unexpected graph diagnostic: %v", failed)
		}

		project := uuid.NewString()
		service := uuid.NewString()
		// Resource prerequisites apply to the unselected flow too. The compile
		// endpoint validates shape; saving rechecks project visibility in its transaction.
		for _, start := range []object{
			{"environmentSetId": uuid.NewString()},
			{"environmentEntries": []any{object{"kind": "SET", "environmentSetId": uuid.NewString()}}},
			{"release": object{"serviceId": service}},
		} {
			input = canvasPlanInput()
			obj(items(at(input, "canvas", "nodes"))[0])["start"] = start
			fail := call("POST", compilePath, input, 400)
			if at(fail, "error", "message") != "使用仓库、变量集或项目服务执行时，请选择所属项目" {
				t.Fatal(fail)
			}
			input["projectId"] = project
			compile(input, "daily")
		}
		call("POST", "operation-plans", input, 404)
		input["projectId"] = systemProject
		call("POST", "operation-plans", input, 404)
		var writes int
		if err := q.row("select (select count(*) from operation_plans)+(select count(*) from operation_plan_versions)+(select count(*) from audit_logs)").Scan(&writes); err != nil || writes != 0 {
			t.Fatal(writes, err)
		}

		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'maintenance','maintenance','u',0,0)", project)
		put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'agent','agent',0,0)", service, project)
		input["projectId"] = project
		created := obj(call("POST", "operation-plans", input, 201)["data"])
		if created["entryStartId"] != "daily" || created["sharedExecution"] != true || !reflect.DeepEqual(created["canvas"], input["canvas"]) {
			t.Fatal(created)
		}
		id := field(created, "id")
		path := "operation-plans/" + id
		updated := canvasPlanInput()
		updated["entryStartId"] = "manual"
		result := obj(call("PATCH", path, updated, 200)["data"])
		if result["entryStartId"] != "manual" || result["version"] != float64(2) {
			t.Fatal(result)
		}
		updated["entryStartId"] = "prepare"
		call("PATCH", path, updated, 400)
		put("update projects set deleted_at=1 where id=?", project)
		call("PATCH", path, input, 404)
		versions := items(call("GET", path+"/versions", nil, 200)["data"])
		if len(versions) != 2 || at(versions[0], "entryStartId") != "manual" || at(versions[1], "entryStartId") != "daily" || !reflect.DeepEqual(at(versions[1], "canvas"), input["canvas"]) {
			t.Fatal(versions)
		}
		var count int
		if err := q.row("select count(*) from operation_plan_versions where plan_id=? and schema_version=3", id).Scan(&count); err != nil || count != 2 {
			t.Fatal(count, err)
		}
		if err := q.row("select count(*) from execution_graph_versions").Scan(&count); err != nil || count != 0 {
			t.Fatal(count, err)
		}

		checkCanvasRuntime(t, q, call, put)
		put("update users set role='ADMIN' where id='u'")
		compile(canvasPlanInput(), "daily")
		put("update users set role='VIEWER' where id='u'")
		call("POST", compilePath, canvasPlanInput(), 403)
		call("POST", "operation-plans", canvasPlanInput(), 403)
		token = ""
		call("POST", compilePath, canvasPlanInput(), 401)
	})
}
