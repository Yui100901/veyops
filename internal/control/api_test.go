package control

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func TestNodePassword(t *testing.T) {
	a := New(nil, false)
	hash := strings.Repeat("0", 32) + ":421ed33f36ccea45abfceb89d5f65fb9258a16b83ca4acceb62b62ab76d080e37c65f8fa780f149506bf87b01cd0d54bdb67ba137a1b3840afbf862251424e47"
	ok, e := a.matches(t.Context(), "fixture-中文", hash)
	if e != nil || !ok {
		t.Fatal("Node scrypt hash rejected", e)
	}
}

func TestControl(t *testing.T) {
	controlDatabases(t, controlScenario)
}

func controlDatabases(t *testing.T, scenario func(*testing.T, string, string)) {
	t.Helper()
	ctx := t.Context()
	locations := map[string]string{"sqlite": filepath.Join(t.TempDir(), "app.db")}
	if dsn := os.Getenv("VEYOPS_TEST_POSTGRES_URL"); dsn != "" {
		db, e := store.Open(ctx, "postgres", dsn, false)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { db.Close() })
		schema := fmt.Sprintf("control_%d", time.Now().UnixNano())
		if _, e = db.Exec("create schema " + schema); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { db.Exec("drop schema " + schema + " cascade") })
		u, e := url.Parse(dsn)
		if e != nil {
			t.Fatal(e)
		}
		q := u.Query()
		q.Set("options", "-c search_path="+schema)
		u.RawQuery = q.Encode()
		locations["postgres"] = u.String()
	}
	for driver, loc := range locations {
		t.Run(driver, func(t *testing.T) { scenario(t, driver, loc) })
	}
}

func controlScenario(t *testing.T, driver, loc string) {
	ctx := t.Context()
	open := func() *store.Store {
		db, e := store.Open(ctx, driver, loc, false)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	db := open()
	if e := db.Migrate(ctx); e != nil {
		t.Fatal(e)
	}
	a := New(db, false)
	a.Vault, _ = secrets.New(make([]byte, 32))
	other := New(open(), false)
	results := make(chan error, 2)
	const pw = "fixture-only-password"
	for _, api := range []*API{a, other} {
		go func() { _, e := api.Initialize(ctx, pw); results <- e }()
	}
	for range 2 {
		if e := <-results; e != nil {
			t.Fatal(e)
		}
	}
	var n int
	if e := db.QueryRow("select count(*) from users").Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	r := chi.NewRouter()
	m, e := Modules("agent-providers,address-sampling,application-packages,registries,runtime-discovery,docker-inventory,auth,credentials,settings,servers,favorites,git-catalog,environment-sets,backups,deployment-config,config-file-results,operation-plans,external-jobs,operation-schedules,inspection-history,monitor-snapshots,monitor-capture,service-log-views,maintenance-windows,notification-inbox")
	if e != nil {
		t.Fatal(e)
	}
	m["agent-policies"] = true
	m["service-sampling"] = true
	m["container-recreation"] = true
	m["fleet-submissions"] = true
	m["execution-graphs"] = true
	m["task-logs"] = true
	m["image-downloads"] = true
	a.Register(r, m, "test")
	var cookie *http.Cookie
	call := func(method, path string, payload object, status int) *httptest.ResponseRecorder {
		t.Helper()
		var b []byte
		if payload != nil {
			b, _ = json.Marshal(payload)
		}
		h := httptest.NewRequest(method, prefix+path, bytes.NewReader(b))
		if cookie != nil {
			h.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, h)
		if status != 0 && w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w
	}
	data := func(w *httptest.ResponseRecorder) object {
		var out struct{ Data object }
		if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		return out.Data
	}
	login := func(name, pass string) *http.Cookie {
		w := call("POST", "auth/login", object{"username": name, "password": pass}, 201)
		return w.Result().Cookies()[0]
	}
	call("POST", "images/diagnostics", object{"serverIds": []string{uuid.NewString()}}, 401)
	call("GET", "credentials", nil, 401)
	call("POST", "auth/login", object{"username": "root", "password": "invalid"}, 401)
	cookie = login("root", pw)
	adminCookie := cookie
	uid := field(data(call("GET", "auth/me", nil, 200)), "id")
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("cookie flags")
	}
	reader := data(call("POST", "users", object{"username": "read-only", "role": "VIEWER", "password": pw}, 201))
	cookie = login("read-only", pw)
	call("GET", "credentials", nil, 403)
	call("POST", "auth/change-password", object{"currentPassword": pw, "newPassword": pw + "2"}, 200)
	call("GET", "auth/me", nil, 401)
	cookie = login("read-only", pw+"2")
	readerCookie := cookie
	call("POST", "tasks/"+uuid.NewString()+"/cancel", nil, 403)
	call("POST", "monitoring/servers/"+uuid.NewString()+"/refresh", nil, 403)
	missingIDs := []string{uuid.NewString(), uuid.NewString()}
	call("POST", "images/diagnostics", object{"serverIds": []string{missingIDs[0], missingIDs[0]}}, 400)
	result := data(call("POST", "images/diagnostics", object{"serverIds": missingIDs}, 201))
	hostRows := items(result["servers"])
	if len(hostRows) != 2 {
		t.Fatal(result)
	}
	for i, host := range hostRows {
		if obj(host)["serverId"] != missingIDs[i] || obj(host)["status"] != "UNAVAILABLE" {
			t.Fatal(result)
		}
	}
	call("GET", "artifact-retention/preview", nil, 403)
	call("GET", "artifact-retention/policy", nil, 403)
	call("PUT", "artifact-retention/policy", object{"maxBuilds": 1, "maxDays": 1}, 403)
	call("DELETE", "artifact-retention/policy", nil, 403)
	call("PUT", "artifact-retention/artifacts/"+uuid.NewString()+"/pin", object{"pinned": true}, 403)
	call("GET", "deployments/approvals", nil, 403)
	call("POST", "app-transfers/tasks/"+uuid.NewString()+"/cleanup", nil, 403)
	call("POST", "servers/"+uuid.NewString()+"/runtime-services/actions/"+uuid.NewString()+"/check", nil, 403)
	call("GET", "app-transfers/servers/"+uuid.NewString()+"/containers", nil, 403)
	call("POST", "app-transfers/servers/"+uuid.NewString()+"/media-target-check", nil, 403)
	call("POST", "monitoring/servers/"+uuid.NewString()+"/snapshots", nil, 403)
	call("POST", "registries", object{"name": "bad", "registryUrl": "reg"}, 403)
	call("POST", "images/registries/any/archive", nil, 403)
	call("POST", "docker-fleet/items/"+uuid.NewString()+"/recheck", nil, 403)
	call("GET", "artifact-retention/jobs/"+uuid.NewString(), nil, 403)
	call("POST", "artifact-retention/jobs/"+uuid.NewString()+"/retry", nil, 403)
	call("GET", "users", nil, 403)
	call("POST", "backups", nil, 403)
	call("GET", "servers/"+uuid.NewString()+"/container-recreations", nil, 403)
	cookie = adminCookie
	call("PATCH", "users/"+field(reader, "id"), object{"status": "DISABLED"}, 200)
	cookie = readerCookie
	call("GET", "auth/me", nil, 401)
	cookie = adminCookie
	project := uuid.NewString()
	qq := &request{api: a, Request: httptest.NewRequest("GET", "/", nil)}
	if _, e := qq.exec("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'test','test',?,0,0)", project, uid); e != nil {
		t.Fatal(e)
	}
	testAppPackageExports(t, qq, uid, call, data)
	testFirstGraphRelease(t, qq, uid, call, data)
	testTaskCancel(t, qq, uid, call, data)
	testRunArchive(t, qq, uid, call, data)
	testCleanupJob(t, qq, project, uid, call, data)
	testProjectReads(t, qq, uid, call, data)
	testRegistryRoutes(t, qq, r, adminCookie, call, data)
	testInitialProvider(t, a, other, qq)
	testOverview(t, qq, uid, project, call, data)
	testProviderRoutes(t, call, data)
	testConversationAPI(t, qq, project, uid, call, data)
	testRetentionPolicy(t, qq, project, call, data)
	t.Run("task image export download", func(t *testing.T) { testImageExportDownload(t, qq, uid, call) })
	newProject := object{"name": "full", "slug": "created", "services": []object{{"name": "svc", "slug": "app", "addresses": []object{{"name": "home", "url": "https://site.test"}}}}, "artifactDefinitions": []object{{"name": "build", "slug": "bundle", "kind": "DIRECTORY", "serviceSlugs": []string{"app"}}}, "environmentSets": []object{{"name": "prod"}}}
	row := data(call("POST", "projects", newProject, 201))
	pid := field(row, "id")
	if pid == "" || row["environmentSetCount"] != float64(1) || row["serviceCount"] != float64(1) {
		t.Fatalf("project resources %v", row)
	}
	var graph string
	if err := qq.row("select draft_json from execution_graphs where project_id=?", pid).Scan(&graph); err != nil || !json.Valid([]byte(graph)) || strings.Contains(graph, "@uuid") {
		t.Fatal("invalid initial graph", err)
	}
	svc := row["services"].([]any)[0].(object)
	testEnvironmentConfigReads(t, qq, pid, field(svc, "id"), project, call, data)
	svcPath := "projects/" + pid + "/services/" + field(svc, "id")
	link := svc["addresses"].([]any)[0].(object)
	testAddressProbeAPI(t, qq, field(link, "id"), call, data)
	if link["url"] != "https://site.test/" {
		t.Fatal(link)
	}
	call("PATCH", svcPath, object{"name": "renamed", "expectedRevision": 1, "addresses": []object{{"id": link["id"], "url": "https://site.test/app", "name": "open"}}}, 200)
	call("PATCH", svcPath, object{"name": "stale", "expectedRevision": 1}, 409)
	call("PATCH", svcPath, object{"expectedRevision": 2, "addresses": []object{{"id": uuid.NewString(), "name": "invalid", "url": "https://site.test"}}}, 400)
	projectDTO := data(call("PATCH", "projects/"+pid, object{"slug": "created", "name": "updated"}, 200))
	latest := projectDTO["services"].([]any)[0].(object)
	if latest["revision"] != float64(2) || latest["name"] != "renamed" {
		t.Fatal(latest)
	}
	call("POST", "users", object{"username": "project-editor", "role": "OPERATOR", "password": pw}, 201)
	cookie = login("project-editor", pw)
	call("POST", "auth/change-password", object{"currentPassword": pw, "newPassword": pw + "3"}, 200)
	editorCookie := login("project-editor", pw+"3")
	cookie = adminCookie
	testConcurrentProjectEdits(t, r, svcPath, 2, adminCookie, editorCookie)
	newProject["slug"] = "rollback"
	newProject["artifactDefinitions"] = []object{{"name": "oops", "kind": "FILE", "slug": "item", "relativePath": "../outside"}}
	call("POST", "projects", newProject, 400)
	var none bool
	if err := qq.row("select exists(select 1 from projects where slug='rollback')").Scan(&none); err != nil || none {
		t.Fatal("partial project survived", err)
	}
	call("DELETE", "projects/"+pid, nil, 200)
	call("PATCH", "projects/"+pid, object{"name": "no", "slug": "no"}, 404)
	env := "projects/" + project + "/environment-sets"
	set := data(call("POST", env, object{"name": "build", "variables": []object{{"key": "PUBLIC", "value": "hello"}, {"key": "TOKEN", "value": "fixture-secret", "isSecret": true}}}, 201))
	id := field(set, "id")
	path := env + "/" + id
	scrubbed := call("GET", path, nil, 200).Body.String()
	if strings.Contains(scrubbed, "fixture-secret") {
		t.Fatal("read returned sensitive variable")
	}
	call("PATCH", path, object{"expectedRevision": 1, "variables": []object{{"key": "TOKEN", "isSecret": true, "keepSecret": true}}}, 200)
	call("PATCH", path, object{"expectedRevision": 1, "name": "stale"}, 409)
	call("PATCH", path, object{"expectedRevision": 2, "variables": []object{{"key": "VEYOPS_SECRET", "value": "x"}}}, 400)
	if got := field(data(call("POST", path+"/variables/TOKEN/reveal", nil, 201)), "value"); got != "fixture-secret" {
		t.Fatal("secret roundtrip")
	}
	testConcurrentProjectEdits(t, r, path, 2, adminCookie, editorCookie)
	call("DELETE", path, object{"expectedRevision": 3}, 200)
	call("POST", path+"/variables/TOKEN/reveal", nil, 404)

	cred := data(call("POST", "credentials", object{"name": "ssh", "type": "SSH_PASSWORD", "secret": object{"password": "fixture"}}, 201))
	listen, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	host := object{"host": "127.0.0.1", "port": listen.Addr().(*net.TCPAddr).Port}
	// Keep the same host key across alternative algorithm handshakes until
	// the test explicitly rotates it.
	var current atomic.Pointer[ssh.ServerConfig]
	serve := func() {
		t.Helper()
		_, key, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		sign, e := ssh.NewSignerFromKey(key)
		if e != nil {
			t.Fatal(e)
		}
		cfg := &ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
			t.Error("probe sent password")
			return nil, fmt.Errorf("unexpected authentication")
		}}
		cfg.AddHostKey(sign)
		current.Store(cfg)
	}
	serve()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, e := listen.Accept()
			if e != nil {
				return
			}
			c.SetDeadline(time.Now().Add(5 * time.Second))
			ssh.NewServerConn(c, current.Load())
			c.Close()
		}
	}()
	defer func() {
		listen.Close()
		<-done
	}()
	probe := data(call("POST", "servers/host-key/probe", host, 201))
	server := data(call("POST", "servers", object{"name": "ssh", "host": host["host"], "port": host["port"], "credentialId": cred["id"], "username": "ops", "hostKeyAcceptanceToken": probe["acceptanceToken"]}, 201))
	sid := field(server, "id")
	testRuntimeOperations(t, qq, sid, uid, call, data)
	testFleetReceiptRoutes(t, qq, sid, uid, call, data, serve)
	serve()
	call("GET", "app-transfers/servers/"+sid+"/containers", nil, 409)
	t.Run("fleet list and export", func(t *testing.T) { testFleetReads(t, qq, sid, uid, call) })
	testReplacementClaim(t, qq, sid, uid, call, data)
	testRecoveryQueue(t, qq, sid, uid, call)
	host["serverId"] = sid
	serve()
	changed := data(call("POST", "servers/host-key/probe", host, 201))
	listen.Close()
	if changed["matchesPrevious"] != false {
		t.Fatal("missed changed SSH key")
	}
	confirm := object{"hostKeyAcceptanceToken": changed["acceptanceToken"]}
	call("POST", "servers/"+sid+"/host-key/accept", confirm, 201)
	call("POST", "servers/"+sid+"/host-key/accept", confirm, 409)
	call("PATCH", "servers/"+sid+"/automatic-execution", object{"enabled": true}, 200)
	preview := func() object {
		return data(call("POST", "commands/preview", object{"serverIds": []string{sid, sid}}, 201))
	}
	beforeRotation := preview()
	appTransferAdmission(t, qq, call, data, sid, uid, field(reader, "id"))
	t.Run("offline package target check without installation key", func(t *testing.T) {
		t.Setenv("NODE_ENV", "production")
		t.Setenv("ENCRYPTION_KEY", "")
		saved := a.Vault
		a.Vault = nil
		defer func() { a.Vault = saved }()
		path := "app-transfers/servers/" + sid + "/media-target-check"
		call("POST", path, object{"resources": []any{}}, 400)
		call("POST", path, object{"resources": []any{object{"kind": "volume", "name": "orders"}}}, 503)
	})
	nativeOperations(t, qq, call, data, sid, field(cred, "id"), beforeRotation)

	if beforeRotation["count"] != float64(1) {
		t.Fatal(beforeRotation)
	}
	call("PATCH", "credentials/"+field(cred, "id"), object{"secret": object{"password": "rotated"}}, 200)
	call("POST", "commands/execute", object{"serverIds": []string{sid}, "confirmed": true, "command": "pwd", "expectedTargetHash": beforeRotation["targetHash"]}, 409)
	if beforeRotation["targetHash"] == preview()["targetHash"] {
		t.Fatal("stale command preview accepted after rotation")
	}
	var can bool
	if e := db.QueryRow("select exists(select 1 from servers s join credentials c on c.id=s.credential_id and c.nonce=s.automatic_execution_credential_nonce)").Scan(&can); e != nil || can {
		t.Fatal("authorization survived credential rotation", e)
	}

	saved := data(call("POST", "saved-targets", object{"name": "production", "includeServerIds": []string{sid, sid}}, 201))
	rule := "saved-targets/" + field(saved, "id")
	call("PATCH", rule, object{"name": "new", "tags": []string{"prod"}, "expectedRevision": 1}, 200)
	call("PATCH", rule, object{"name": "stale", "tags": []string{"dev"}, "expectedRevision": 1}, 409)
	call("DELETE", rule, nil, 200)
	service, environment, version := uuid.NewString(), uuid.NewString(), uuid.NewString()
	content := "services: {}"
	check := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	if _, e := qq.exec("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'app','app',0,0)", service, project); e != nil {
		t.Fatal(e)
	}
	if _, e := qq.exec("insert into environments(id,project_id,name,slug,created_at,updated_at) values(?,?,'prod','prod',0,0)", environment, project); e != nil {
		t.Fatal(e)
	}
	if _, e := qq.exec("insert into service_compose_templates(id,service_id,environment_id,version,content,checksum,created_by,created_at) values(?,?,?,1,?,?,?,0)", version, service, environment, content, check, uid); e != nil {
		t.Fatal(e)
	}
	compose := "services/" + service + "/environments/" + environment + "/compose-templates"
	call("GET", compose, nil, 200)
	if got := data(call("GET", compose+"/"+version, nil, 200))["content"]; got != content {
		t.Fatal(got)
	}
	if _, e := qq.exec("update service_compose_templates set content='invalid' where id=?", version); e != nil {
		t.Fatal(e)
	}
	call("GET", compose+"/"+version, nil, 409)
	// Archived hosts stay addressable by ID in stored targets even when a new host has the same name.
	inactive, legacy, emptyTarget := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, e := qq.exec("insert into servers(id,name,host,username,is_active,created_at,updated_at) values(?,'ssh','archived.test','ops',0,0,0)", inactive); e != nil {
		t.Fatal(e)
	}
	if _, e := qq.exec("insert into deployment_targets(id,name,created_at,updated_at) values(?,'older',0,0),(?,'empty',0,0)", legacy, emptyTarget); e != nil {
		t.Fatal(e)
	}
	if _, e := qq.exec("insert into deployment_target_servers(target_id,server_id,sort_order) values(?,?,1),(?,?,0)", legacy, sid, legacy, inactive); e != nil {
		t.Fatal(e)
	}
	if got := data(call("GET", "deployment-targets/"+legacy, nil, 200))["serverIds"]; encode(got) != encode([]string{inactive, sid}) {
		t.Fatal("historical target lost member identity or order", got)
	}
	if got := data(call("GET", "deployment-targets/"+emptyTarget, nil, 200))["serverIds"]; encode(got) != "[]" {
		t.Fatal("empty target returned invalid member list", got)
	}
	call("POST", "commands/preview", object{"deploymentTargetIds": []string{legacy}}, 400)
	call("GET", "deployment-targets", nil, 200)
	call("GET", "deployment-targets/"+uuid.NewString(), nil, 404)
	group := object{"name": "same-name", "serverIds": []string{sid}}
	call("POST", "server-groups", group, 201)
	call("PATCH", "credentials/"+field(cred, "id"), object{"status": "DISABLED"}, 200)
	// Grouping no longer depends on SSH readiness. Execution still does.
	unready := data(call("POST", "server-groups", group, 201))
	call("POST", "commands/preview", object{"groupIds": []any{unready["id"]}}, 400)
	call("PATCH", "credentials/"+field(cred, "id"), object{"status": "ACTIVE"}, 200)
	var denied atomic.Bool
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if denied.Load() {
			http.Error(w, "denied", 403)
			return
		}
		if r.URL.Query().Get("page") != "1" {
			fmt.Fprint(w, "[]")
			return
		}
		base := "http://" + r.Host + "/team/app"
		json.NewEncoder(w).Encode([]object{{"id": 1, "name": "app", "full_name": "team/app", "html_url": base, "clone_url": base + ".git", "private": false}})
	}))
	defer remote.Close()
	src := data(call("POST", "git-sources", object{"name": "fixture", "account": "team", "provider": "GITEA", "instance": remote.URL, "enabled": true, "sharePrivate": false}, 201))
	source := field(src, "id")
	refresh := "git-sources/" + source + "/refresh"
	repos := "projects/" + project + "/git-sources/" + source + "/repositories"
	call("POST", refresh, nil, 201)
	call("GET", repos, nil, 200)
	body := object{"selections": []object{{"remoteId": "1"}}}
	call("POST", repos, body, 201)
	call("POST", repos, body, 201)
	if e := db.QueryRow("select count(*) from repositories").Scan(&n); e != nil || n != 1 {
		t.Fatal("non-idempotent import", n, e)
	}
	denied.Store(true)
	call("POST", refresh, nil, 409)
	call("GET", repos, nil, 409)

	checkPendingApprovals(t, qq, uid, call)
	checkRotation(t, qq, project, call, data)
	authenticatedProbe(t, &request{api: a, Request: httptest.NewRequest("POST", "/", nil), token: cookie.Value}, call, data)
	archiveScenario(t, qq, uid, call, data)
	if _, e := db.Exec("alter table audit_logs rename to unavailable_audits"); e != nil {
		t.Fatal(e)
	}
	call("POST", "credentials", object{"name": "must-roll-back", "type": "SSH_PASSWORD", "secret": object{"password": "fixture"}}, 500)
	if e := db.QueryRow("select count(*) from credentials where name='must-roll-back'").Scan(&n); e != nil || n != 0 {
		t.Fatal("write committed without audit", n, e)
	}
}

func testConcurrentProjectEdits(t *testing.T, handler http.Handler, path string, revision int, users ...*http.Cookie) {
	t.Helper()
	start := make(chan struct{})
	results := make(chan int, len(users))
	for i, cookie := range users {
		go func() {
			body, _ := json.Marshal(object{"name": fmt.Sprintf("review-%d", i), "expectedRevision": revision})
			req := httptest.NewRequest("PATCH", prefix+path, bytes.NewReader(body))
			req.AddCookie(cookie)
			w := httptest.NewRecorder()
			<-start
			handler.ServeHTTP(w, req)
			results <- w.Code
		}()
	}
	close(start)
	counts := map[int]int{}
	for range users {
		counts[<-results]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatalf("concurrent %s revision %d responses: %v", path, revision, counts)
	}
}
