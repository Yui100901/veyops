package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentPublishedFlowEvidence(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		turn := chatTurn{project: f.project}
		read := func(draft bool) string {
			t.Helper()
			v, err := turn.readTool(f.q, "list_execution_flows", object{"projectId": f.project, "draft": draft})
			if err != nil {
				t.Fatal(err)
			}
			return encode(v)
		}
		prior := read(true)
		// Only the released graph has these bindings. No need for a live repository.
		flows := items(f.def["flows"])
		build, deploy := obj(flows[0]), obj(flows[1])
		repo := uuid.NewString()
		findObject(items(build["nodes"]), "type", "START")["start"] = object{
			"sources":   []object{{"id": "src", "repositoryId": repo, "ref": object{"kind": "BRANCH", "value": "main"}}},
			"artifacts": []object{{"artifactDefinitionId": "app"}},
		}
		findObject(items(build["nodes"]), "type", "END")["finish"] = object{"artifacts": []object{{"artifactDefinitionId": "app", "path": "private-location"}}}
		findObject(items(deploy["nodes"]), "type", "START")["start"] = object{
			"release":   object{"serviceId": "service"},
			"artifacts": []object{{"artifactDefinitionId": "app", "source": "UPSTREAM"}, {"artifactDefinitionId": "image", "source": "RUN_PARAMETER"}, {"artifactDefinitionId": "archive", "source": "FIXED", "artifactId": "private-version"}},
		}
		f.put(t, "update execution_graph_versions set definition_json=? where graph_id=?", encode(f.def), f.project)
		add := func(flow, kind string, version, enabled int, cfg object) {
			t.Helper()
			cfg["credentialId"] = "private-credential"
			cfg["inputValue"] = "private-input"
			cfg["parameterMappings"] = object{"URL": "private-value"}
			f.put(t, `insert into execution_graph_triggers(id,project_id,flow_id,version,name,kind,config_json,enabled,created_by,created_at,updated_at)
     values(?,?,?,?,?,?,?,?,'u',0,0)`, uuid.NewString(), f.project, flow, version, "private-"+uuid.NewString(), kind, encode(cfg), enabled)
		}
		pin := strings.Repeat("a", 64)
		add("start", "WEBHOOK", 1, 0, object{"webhookProtocol": "GITEA", "sourceId": "src"})
		add("start", "CRON", 1, 1, object{"cronMode": "POLL", "timeZone": "Asia/Shanghai", "cron": "*/5 * * * *", "planPin": pin})
		add("start", "API", 1, 1, object{})
		add("start", "WEBHOOK", 1, 0, object{"unpublished": true, "webhookProtocol": "BEARER"})
		add("start", "API", 2, 0, object{})
		add("second", "UPSTREAM", 1, 1, object{"upstreamFlowId": "start", "upstreamStatus": "SUCCESS", "planPin": pin})
		got := read(false)
		if got != read(false) || prior != read(true) || strings.Contains(got, "private-") || strings.Contains(got, pin) || strings.Contains(got, "BEARER") || strings.Contains(got, f.server) {
			t.Fatalf("unexpected release evidence: %s", got)
		}
		doc, err := parseObject(`{"list":` + got + `}`)
		if err != nil {
			t.Fatal(err)
		}
		published := items(doc["list"])
		b := findObject(published, "id", "start")
		rules := items(b["publishedTriggers"])
		hook, cron, api := findObject(rules, "kind", "WEBHOOK"), findObject(rules, "kind", "CRON"), findObject(rules, "kind", "API")
		if len(items(b["checkoutBranches"])) != 1 || len(published) != 2 || len(rules) != 3 ||
			hook["webhookProtocol"] != "GITEA" || hook["enabled"] != false || hook["branch"] != "main" ||
			cron["enabled"] != true || cron["cronMode"] != "POLL" || cron["cron"] != "*/5 * * * *" ||
			cron["timeZone"] != "Asia/Shanghai" || cron["repositoryId"] != repo ||
			api["enabled"] != false || api["requiresAuthorization"] != true {
			t.Fatal(got)
		}
		d := findObject(published, "id", "second")
		upstream := findObject(items(d["publishedTriggers"]), "kind", "UPSTREAM")
		if upstream["upstreamFlowId"] != "start" || upstream["enabled"] != true || upstream["upstreamStatus"] != "SUCCESS" ||
			encode(b["artifactDefinitionIds"]) != `["app"]` ||
			at(findObject(items(b["artifactInputs"]), "artifactDefinitionId", "app"), "source") != "CURRENT" {
			t.Fatal(got)
		}
		for id, source := range map[string]string{"app": "UPSTREAM", "image": "RUN_PARAMETER", "archive": "FIXED"} {
			if findObject(items(d["artifactInputs"]), "artifactDefinitionId", id)["source"] != source {
				t.Fatal(got)
			}
		}
		turn.page = object{"serviceId": "service"}
		if v := read(false); strings.Contains(v, "start") || !strings.Contains(v, `"upstreamUnavailable":true`) || strings.Contains(v, repo) {
			t.Fatal(v)
		}
		turn.page = object{"repositoryId": repo}
		if v := read(false); strings.Contains(v, "second") || !strings.Contains(v, "start") {
			t.Fatal(v)
		}
		turn.page = nil
		for _, key := range []string{"", f.project} {
			restricted := func(grant conversationScope) string {
				t.Helper()
				v, err := turn.projectTool(f.q, f.project, "list_execution_flows", map[string]proposalScope{key: {conversationScope: grant}})
				if err != nil {
					t.Fatal(err)
				}
				return encode(v)
			}
			if v := restricted(conversationScope{RepositoryIDs: []string{}}); strings.Contains(v, repo) || strings.Contains(v, "start") || !strings.Contains(v, "upstreamUnavailable") {
				t.Fatal(v)
			}
			for _, action := range []string{"list_project_resources", "get_project"} {
				if v := restricted(conversationScope{DeniedActions: []string{action}}); strings.Contains(v, repo) || strings.Contains(v, "artifact") ||
					strings.Contains(v, "main") || !strings.Contains(v, "publishedTriggers") {
					t.Fatal(v)
				}
			}
		}
		f.put(t, "update execution_graph_versions set retired_at=1 where graph_id=?", f.project)
		if v := read(false); v != "[]" {
			t.Fatal(v)
		}
		f.put(t, "update execution_graphs set published_version=null where project_id=?", f.project)
		if v := read(false); v != "[]" {
			t.Fatal(v)
		}
	})
}

func TestAgentPublishedRoutesAndSourceSelection(t *testing.T) {
	flow, err := parseObject(`{"nodes":[
  {"id":"fork","type":"CONDITION","condition":{"expression":"private-expression"}},
  {"id":"parallel","type":"PARALLEL"},
  {"id":"a","type":"SHELL","command":"private-command"},
  {"id":"join","type":"ACTION","operation":"JOIN"}],
  "edges":[
  {"from":"fork","to":"a","when":"CASE:private-case"},
  {"from":"fork","to":"parallel","when":"DEFAULT"},
  {"from":"parallel","to":"b"},
  {"from":"b","to":"join"},
  {"from":"a","to":"join"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	evidence := object{}
	publishedRoutes(evidence, flow)
	routes := evidence["routes"].([]object)
	if len(routes) != 5 || routes[0]["when"] != "CASE" || routes[1]["when"] != "DEFAULT" || routes[1]["to"] != "parallel" ||
		routes[2]["fromType"] != "PARALLEL" || routes[3]["toType"] != "JOIN" ||
		evidence["joinPolicy"] != "ALL_SELECTED_BRANCHES" || strings.Contains(encode(evidence), "private-") {
		t.Fatal(evidence)
	}
	turn := chatTurn{page: object{"repositoryId": "repo"}}
	sources := []any{object{"id": "one", "repositoryId": "repo"}, object{"id": "two", "repositoryId": "other"}}
	for _, cfg := range []object{{}, {"sourceId": "two"}, {"sourceId": "not-present"}, {"sourceId": "one", "repositoryId": "different"}} {
		dst := object{}
		turn.publishedTriggerSource(dst, sources, cfg)
		if len(dst) > 0 {
			t.Fatal(dst)
		}
	}
	dst := object{}
	turn.publishedTriggerSource(dst, sources, object{"sourceId": "one", "tagPattern": "release-*"})
	if dst["tagPattern"] != "release-*" || dst["branch"] != nil || dst["usesDefaultBranch"] != nil {
		t.Fatal(dst)
	}
}
