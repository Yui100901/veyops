package control

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestNativeTriggerTagPattern(t *testing.T) {
	for _, s := range []string{"1.2.3", "v0.0.1", "v1.7.3-rc.1+build.34", "1.0.0-beta", "v31.19.22+230"} {
		if !acceptsTag("SEMVER", tagRefRoot+s) {
			t.Errorf("missed %q", s)
		}
	}
	for _, s := range []string{"v01.2.3", "v1.2", "v1.2.3-00", "v0.0.1-", "v1.2.3+", "1.2.3.4", "v1.0.0-pre..x", "v0.2.0.0", "r1.2.3"} {
		if acceptsTag("SEMVER", tagRefRoot+s) {
			t.Errorf("unrequested version %q", s)
		}
	}
	for _, s := range []string{"", "**", "ref*more", "v?*", "/foo*", "-a*", "refs/tags/*", "..*", "v[0-9]*", "release/*/*", "v*\\", "v *"} {
		if validTagPattern(s) {
			t.Errorf("unsafe prefix %q", s)
		}
	}
	if !acceptsTag("*", tagRefRoot+"rc") || !acceptsTag("release/*", tagRefRoot+"release/2026-03") || acceptsTag("v*", tagRefRoot+"V3") || acceptsTag("*", "refs/heads/v1.0.2") || acceptsTag("*", tagRefRoot+"a..b") {
		t.Fatal("expected literal tag matching")
	}
	if !strings.Contains(encode(graphToolSchema(true, true)), "tagPattern") || strings.Contains(encode(graphToolSchema(false, true)), "tagPattern") || strings.Contains(encode(agentGraphSchemaFor(true)), "tagPattern") {
		t.Fatal("lost schema isolation")
	}
}

func checkTagDeliveries(t *testing.T, f *ruleFixture, clone, repo, a, b string, post func(object, object, map[string]string, bool, int) object) {
	t.Helper()
	for _, bad := range []object{
		{"kind": "WEBHOOK", "ref": "refs/heads/main", "tagPattern": "*"},
		{"kind": "WEBHOOK", "tagPattern": "v**"},
		{"kind": "API", "tagPattern": "SEMVER"},
		{"kind": "CRON", "cron": "* * * * *", "cronMode": "POLL", "tagPattern": "v*"},
	} {
		bad["name"], bad["enabled"], bad["flowId"] = "invalid", false, "start"
		f.post(t, "", bad, 400)
	}
	hook := f.post(t, "", object{"kind": "WEBHOOK", "name": "release", "webhookProtocol": "GITEA", "enabled": true, "flowId": "start", "tagPattern": "SEMVER", "repositoryId": repo}, 201)
	if hook["tagPattern"] != "SEMVER" || hook["sourceId"] != "watched" {
		t.Fatal("unbound tag")
	}
	send := func(key, ref, hash, url, kind string, want int) object {
		body := object{"ref": ref, "after": hash, "repository": object{"full_name": "team/App", "clone_url": url}}
		if kind == "create" {
			delete(body, "after")
			body["ref_type"], body["sha"] = "tag", hash
		}
		mac := hmac.New(sha256.New, []byte(field(hook, "secret")))
		mac.Write([]byte(encode(body)))
		return post(hook, body, map[string]string{"X-Gitea-Event": kind, "X-Gitea-Signature": fmt.Sprintf("%x", mac.Sum(nil)), "X-Gitea-Delivery": key}, false, want)
	}
	for _, v := range []object{
		send("branch", "refs/heads/main", a, clone, "push", 200),
		send("other", "refs/tags/build-7", a, clone, "push", 200),
		send("moved", "refs/tags/v1.2.3", a, clone, "push", 200),
		send("deleted", "refs/tags/v1.2.3", strings.Repeat("0", 40), clone, "push", 200),
		send("badrepo", "refs/tags/v1.2.3", b, clone+"-other", "push", 200),
		send("missing", "refs/tags/v2.1.2", b, clone, "push", 409),
	} {
		if v["status"] != "IGNORED" && v["status"] != "REJECTED" {
			t.Fatalf("unexpected tag dispatch: %v", v)
		}
	}
	f.count(t, "execution_flow_runs", 4)
	raw := strings.Repeat("c", 40)
	res := send("annotated", "refs/tags/v1.2.3", raw, clone, "push", 202)
	if res["status"] != "QUEUED" || at(res, "metadata", "commitSha") != b || at(res, "metadata", "ref") != "refs/tags/v1.2.3" {
		t.Fatal(res)
	}
	if send("annotated", "refs/tags/v1.2.3", raw, clone, "push", 200)["id"] != res["id"] {
		t.Error("replay replaced delivery")
	}
	if dup := send("duplicate", "v1.2.3", b, clone, "create", 200); dup["status"] != "IGNORED" || dup["duplicateOf"] != res["id"] {
		t.Fatal(dup)
	}
	if next := send("lightweight", "v1.2.4", b, clone, "create", 202); next["status"] != "QUEUED" {
		t.Fatal(next)
	}
	f.count(t, "execution_graph_source_observations where ref like 'refs/tags/%' and commit_sha=?", 2, b)
	f.count(t, "execution_flow_runs where inputs_json like ? and inputs_json like ? and inputs_json like ?", 2, "%eventPinned%true%", "%refs/tags/v1.2.%", "%"+b+"%")
	f.count(t, "execution_flow_runs", 6)
}
