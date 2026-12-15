package control

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestAccessBoundaries(t *testing.T) {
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
		q := &request{api: api, Request: httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)}
		put := func(sql string, args ...any) {
			t.Helper()
			if _, err := q.exec(sql, args...); err != nil {
				t.Fatal(err)
			}
		}
		tokens := map[string]string{}
		for _, role := range []string{"VIEWER", "OPERATOR"} {
			token := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
			put("insert into users(id,username,password_hash,role,created_at,updated_at) values(?,?,'fixture',?,0,0)", role, role, role)
			put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values(?,?,?,?,0)", uuid.NewString(), role, tokenHash(token), now()+600000)
			tokens[role] = token
		}
		router := chi.NewRouter()
		modules, err := Modules(strings.Join(availableModules, ","))
		if err != nil {
			t.Fatal(err)
		}
		api.Register(router, modules, "fixture")
		checkRouteRoles(t, router, tokens)
		t.Run("operator-owned preview and task targets", func(t *testing.T) {
			put("insert into users(id,username,password_hash,role,created_at,updated_at) values('other','other','fixture','OPERATOR',0,0)")
			id := uuid.NewString()
			target := uuid.NewString()
			put("insert into config_file_previews(id,owner_id,created_at,expires_at,path,sensitive,validation,source_digest,targets_json) values(?,'other',0,?,'/tmp/check',1,'NONE','fixture','[]')", id, now()+60000)
			body := encode(object{"serverIds": []string{target}, "createServerIds": []string{}})
			request := httptest.NewRequestWithContext(t.Context(), "POST", prefix+"config-files/previews/"+id+"/confirm", strings.NewReader(body))
			request.AddCookie(&http.Cookie{Name: "veyops_session", Value: tokens["OPERATOR"]})
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != 403 {
				t.Fatal("another operator continued the preview", response.Code)
			}
			otherTask := uuid.NewString()
			for _, task := range []string{id, otherTask} {
				put("insert into tasks(id,task_type,created_by,payload_json,created_at,updated_at) values(?,'COMMAND','OPERATOR','{}',0,0)", task)
			}
			put("insert into task_targets(id,task_id,host_snapshot,server_name_snapshot) values(?,?,'fixture','fixture')", target, otherTask)
			request = httptest.NewRequestWithContext(t.Context(), "GET", prefix+"tasks/"+id+"/targets/"+target+"/logs", nil)
			request.AddCookie(&http.Cookie{Name: "veyops_session", Value: tokens["OPERATOR"]})
			response = httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != 404 {
				t.Fatal("target from another task was accepted", response.Code)
			}
		})
		t.Run("recipient and audit transaction", func(t *testing.T) {
			id := uuid.NewString()
			put("insert into operations_notices(id,user_id,event_key,title,message,href,level,created_at) values(?,'OPERATOR','fixture','note','public content','#','FAILURE',0)", id)
			call := func(method, route, role string, want int) {
				t.Helper()
				req := httptest.NewRequestWithContext(t.Context(), method, prefix+route, nil)
				req.AddCookie(&http.Cookie{Name: "veyops_session", Value: tokens[role]})
				resp := httptest.NewRecorder()
				router.ServeHTTP(resp, req)
				if resp.Code != want {
					t.Fatalf("%s %s (%s): got %d want %d", method, route, role, resp.Code, want)
				}
			}
			route := "notifications/" + id + "/read"
			call("PATCH", route, "VIEWER", 404)
			call("PATCH", "notifications/read-all", "VIEWER", 200)
			put("alter table audit_logs rename to unavailable_audits")
			call("PATCH", route, "OPERATOR", 500)
			var unread int
			if err := q.row("select count(*) from operations_notices where id=? and read_at is null", id).Scan(&unread); err != nil || unread != 1 {
				t.Fatal("failed or unauthorized read changed recipient state", unread, err)
			}
			put("alter table unavailable_audits rename to audit_logs")
			call("PATCH", route, "OPERATOR", 200)
			var records int
			if err := q.row("select count(*) from audit_logs where action='notification.read' and resource_id=? and user_id='OPERATOR'", id).Scan(&records); err != nil || records != 1 {
				t.Fatal("missing actor-bound audit", records, err)
			}
		})

		p, g := uuid.NewString(), uuid.NewString()
		put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'graph','graph','OPERATOR',0,0)", p)
		put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values(?,?,1,'{}',0,0)", g, p)
		put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,'{}',0,'OPERATOR')", uuid.NewString(), g)
		for _, change := range []string{"session revoked", "role changed", "project archived", "version retired", "live"} {
			t.Run(change, func(t *testing.T) {
				wait := make(chan struct{})
				target := uuid.NewString()
				runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/_preview-targets") {
						json.NewEncoder(w).Encode(object{"data": object{"serverIds": []string{target}, "batchId": uuid.NewString()}})
						return
					}
					select {
					case <-wait:
						json.NewEncoder(w).Encode(object{"data": object{"configurationHash": strings.Repeat("a", 64)}})
					case <-r.Context().Done():
					}
				}))
				defer runner.Close()
				upstream, _ := url.Parse(runner.URL)
				api.SharedGraph = &SharedPlanGraph{Origin: upstream}
				gateway := httptest.NewServer(router)
				defer gateway.Close()
				req, _ := http.NewRequestWithContext(t.Context(), "POST", gateway.URL+prefix+"projects/"+p+"/execution-graph/flows/start/preview-targets/stream", strings.NewReader(`{"version":1}`))
				req.AddCookie(&http.Cookie{Name: "veyops_session", Value: tokens["OPERATOR"]})
				client := http.Client{Timeout: 8 * time.Second}
				resp, err := client.Do(req)
				if err != nil {
					close(wait)
					t.Fatal(err)
				}
				defer resp.Body.Close()
				lines := bufio.NewReader(resp.Body)
				first, err := lines.ReadString('\n')
				if err != nil || !strings.Contains(first, `"completed":0`) {
					close(wait)
					t.Fatal("expected initial progress", first, err)
				}
				switch change {
				case "session revoked":
					put("update auth_sessions set revoked_at=1 where user_id='OPERATOR'")
					defer put("update auth_sessions set revoked_at=null where user_id='OPERATOR'")
				case "role changed":
					put("update users set role='VIEWER' where id='OPERATOR'")
					defer put("update users set role='OPERATOR' where id='OPERATOR'")
				case "project archived":
					put("update projects set deleted_at=1 where id=?", p)
					defer put("update projects set deleted_at=null where id=?", p)
				case "version retired":
					put("update execution_graph_versions set retired_at=1 where graph_id=?", g)
					defer put("update execution_graph_versions set retired_at=null where graph_id=?", g)
				}
				close(wait)
				rest, err := io.ReadAll(lines)
				if err != nil || change == "live" && !strings.Contains(string(rest), target) || change != "live" && len(rest) != 0 {
					t.Fatal("unexpected post-change stream", string(rest), err)
				}
			})
		}
	})
}

// Exercise every Go-mounted protected route as a guest. For migrated routes
// also check the forbidden roles from the frozen Nest controller inventory.
func checkRouteRoles(t *testing.T, r chi.Router, tokens map[string]string) {
	t.Helper()
	inventory, err := os.ReadFile("../../tools/migration-baseline/inventory.tsv")
	if err != nil {
		t.Fatal(err)
	}
	params := regexp.MustCompile(`/(:[A-Za-z0-9_]+|\{[^}]+\})`)
	roles := map[string]string{
		"PUT /api/v1/ai/providers/order":                            "ADMIN",
		"POST /api/v1/app-transfers/packages/media-preview":         "ADMIN",
		"POST /api/v1/app-transfers/servers/:id/media-target-check": "ADMIN",
		"POST /api/v1/docker-fleet/items/:id/recheck":               "ADMIN",
		"POST /api/v1/images/registries/:id/archive":                "ADMIN,OPERATOR",
		"POST /api/v1/monitoring/servers/:id/capacity/directories":  "ADMIN,OPERATOR",
	}
	for line := range strings.SplitSeq(string(inventory), "\n") {
		cols := strings.Split(line, "\t")
		if len(cols) >= 4 && cols[0] == "route" {
			roles[cols[1]+" "+params.ReplaceAllString(cols[2], "/:id")] = cols[3]
		}
	}
	protected, matched := 0, 0
	err = chi.Walk(r, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := method + " " + params.ReplaceAllString(pattern, "/:id")
		allowed := roles[key]
		if allowed == "public" || allowed == "webhook" {
			return nil
		}
		protected++
		if allowed != "" {
			matched++
		}
		path := params.ReplaceAllString(pattern, "/"+uuid.NewString())
		for _, role := range []string{"", "VIEWER", "OPERATOR"} {
			if role != "" && (allowed == "" || strings.Contains(allowed, role)) {
				continue
			}
			req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
			want := 401
			if role != "" {
				want = 403
				req.AddCookie(&http.Cookie{Name: "veyops_session", Value: tokens[role]})
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != want {
				t.Errorf("%s %s with role %q: got %d, want %d", method, pattern, role, w.Code, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("checked %d protected Go routes, %d with known role contracts", protected, matched)
}
