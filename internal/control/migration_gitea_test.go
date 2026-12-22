package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Read the same delivery status and response as Gitea's Recent Deliveries
// view. This is a read-only connection to the disposable 1.24 fixture only.
func (g *giteaFixture) receipt(t *testing.T, hook any, after int64, want int, code string) (int64, object) {
	t.Helper()
	until := time.Now().Add(35 * time.Second)
	for time.Now().Before(until) {
		var task int64
		var delivery, raw string
		var success int
		err := g.db.QueryRowContext(t.Context(), `select id,uuid,response_content,is_succeed from hook_task where hook_id=? and is_delivered=1
 and length(response_content)>0 and id>? and event_type='push' order by id limit 1`, hook, after).Scan(&task, &delivery, &raw, &success)
		if errors.Is(err, sql.ErrNoRows) || err != nil && strings.Contains(err.Error(), "SQLITE_BUSY") {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			Status int
			Body   string
		}
		var body object
		if json.Unmarshal([]byte(raw), &r) != nil || json.Unmarshal([]byte(r.Body), &body) != nil {
			t.Fatal("Gitea did not receive a JSON response")
		}
		key := "data"
		if want >= 400 {
			key = "error"
		}
		v := obj(body[key])
		if r.Status != want || v["code"] != code || v["deliveryId"] != delivery || field(v, "id") == "" || success != flag(want < 300) {
			t.Fatalf("delivery %s: status=%d code=%v succeeded=%d", delivery, r.Status, v["code"], success)
		}
		t.Logf("delivery %s: HTTP %d %s", delivery, r.Status, code)
		return task, v
	}
	t.Fatal("Gitea delivery did not complete")
	return 0, nil
}

func TestGiteaMigration(t *testing.T) {
	g := newGiteaFixture(t)
	controlDatabases(t, func(t *testing.T, driver, location string) {
		p := newPilotGraph(t, driver, location)
		p.worker(t)
		api := p.q.api
		api.WakeWorker = api.GraphRunner.Wake
		name := "pilot-" + uuid.NewString()[:8]
		path := "/repos/pilot/" + name
		repository := g.post(t, "/user/repos", object{"name": name, "private": false, "default_branch": "main", "auto_init": true})
		clone := g.base + "/pilot/" + name + ".git"
		if repository["clone_url"] != clone {
			t.Fatal("unexpected Git endpoint")
		}
		dir := t.TempDir()
		g.git(t, dir, "clone", "--quiet", clone, ".")
		repo := ruleResponse(t, p.call(t, "POST", "projects/"+p.project+"/repositories", object{"name": name, "cloneUrl": clone, "provider": "GITEA"}, nil), 201)
		nodes := items(p.flow["nodes"])
		obj(at(nodes[0], "start"))["sources"] = []any{object{"id": "watched", "repositoryId": repo["id"], "ref": object{"kind": "BRANCH", "value": "main"}}}
		p.flow["nodes"] = []any{nodes[0], object{"id": "clone", "name": "Checkout", "type": "CHECKOUT"},
			object{"id": "build", "name": "Build sample", "type": "BUILD", "build": object{"buildCommand": "test -s " + name + "/ready || exit 42"}}, nodes[2]}
		p.flow["edges"] = []any{object{"from": "start", "to": "clone"}, object{"from": "clone", "to": "build"}, object{"from": "build", "to": "end"}}
		p.publish(t)
		ruleResponse(t, p.call(t, "PUT", "notifications/flows", object{"subscriptions": []object{{"projectId": p.project, "flowId": "start", "mode": "RECOVERY"}}}, nil), 200)
		site := httptest.NewServer(p.router)
		defer site.Close()
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "WEBHOOK")
		rule := p.post(t, "triggers", object{"kind": "WEBHOOK", "flowId": "start", "name": "pilot", "enabled": true, "webhookProtocol": "GITEA", "pushFilter": object{
			"branches": []string{"main", "release/*"}, "paths": []string{"ready", "app"}}}, 201)
		hook := g.post(t, path+"/hooks", object{"type": "gitea", "config": object{"url": site.URL + prefix + "graph-webhooks/" + field(rule, "id"), "content_type": "json", "secret": rule["secret"]}, "events": []string{"push"}, "active": true})
		var last int64
		push := func(branch string, want int, code string) object {
			t.Helper()
			g.git(t, dir, "add", "-A")
			g.git(t, dir, "commit", "--allow-empty", "-m", uuid.NewString())
			g.git(t, dir, "push", "origin", "HEAD:refs/heads/"+branch)
			next, v := g.receipt(t, hook["id"], last, want, code)
			last = next
			events := p.call(t, "GET", p.base+"triggers/"+field(rule, "id")+"/events?deliveryId="+field(v, "deliveryId"), nil, nil)
			if events.Code != 200 || !strings.Contains(events.Body.String(), field(v, "id")) {
				t.Fatal("receipt missing from trigger history")
			}
			return v
		}
		push("other", 200, "IGNORED")
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "API")
		push("main", 403, "NOT_AUTHORIZED")
		t.Setenv("VEYOPS_AUTO_DELIVERY_TRIGGERS", "WEBHOOK")
		push("main", 200, "IGNORED")
		p.count(t, "execution_flow_runs", 0)
		for i, branch := range []string{"main", "release/sibling", "main"} {
			if i < 2 {
				if err := os.WriteFile(filepath.Join(dir, []string{"app", "ready"}[i]), []byte("sample"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			v := push(branch, 202, "ACCEPTED")
			status := "SUCCESS"
			if i == 0 {
				status = "FAILED"
			}
			p.wait(t, v, status)
			results := ruleResponse(t, p.call(t, "GET", "access/history?q="+field(v, "deliveryId"), nil, nil), 200)
			entries := items(results["items"])
			if len(entries) != 1 || at(entries[0], "id") != v["runId"] || at(entries[0], "status") != status || i == 0 && at(entries[0], "failure", "nodeId") != "build" {
				t.Fatal("delivery did not resolve to the expected run")
			}
			for range 2 {
				if err := api.FlowNoticeSweep(api.GraphRunner.Guard)(t.Context(), now()); err != nil {
					t.Fatal(err)
				}
			}
			rows := items(ruleResponse(t, p.call(t, "GET", "notifications", nil, nil), 200)["items"])
			title := "构建失败"
			if i == 2 {
				title = "已恢复"
			}
			if len(rows) != 1+i/2 || !strings.Contains(field(obj(rows[0]), "title"), title) || !strings.Contains(field(obj(rows[0]), "message"), "refs/heads/main") ||
				branch == "main" && !strings.Contains(field(obj(rows[0]), "message"), field(v, "deliveryId")) {
				t.Fatal("unexpected inbox result for " + branch)
			}
		}
		p.count(t, "execution_flow_runs", 3)
		p.count(t, "notification_mail", 0)
	})
}
