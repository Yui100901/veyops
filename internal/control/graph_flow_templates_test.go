package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestFlowTemplateContracts(t *testing.T) {
	for _, spec := range flowTemplateCatalog() {
		for _, key := range []string{"name", "description", "entries", "artifactTypes", "required", "optional", "defaults", "conflicts"} {
			if spec[key] == nil {
				t.Fatalf("%v missing %s", spec["id"], key)
			}
		}
	}
	for reason, bad := range map[string]object{
		"unknown":             {"templateId": "BAD"},
		"missing build":       {"templateId": "BUILD_DEPLOY", "deployCommand": "echo ok"},
		"unexpected deploy":   {"templateId": "BUILD_ONLY", "buildCommand": "make", "deployCommand": "echo ok"},
		"no history selector": {"templateId": "HISTORY_DEPLOY", "deployCommand": "echo ok"},
		"wrong source":        {"templateId": "HISTORY_DEPLOY", "deployCommand": "echo ok", "artifactInputs": []any{object{"source": "CURRENT"}}},
		"rebuild":             {"templateId": "HISTORY_DEPLOY", "deployCommand": "echo ok", "steps": []any{object{"kind": "BUILD"}}, "artifactInputs": []any{object{}}},
		"extra trigger":       {"templateId": "HISTORY_DEPLOY", "deployCommand": "echo ok", "triggers": []any{object{"kind": "API"}}, "artifactInputs": []any{object{}}},
		"no checks":           {"templateId": "PARALLEL_DEPLOY", "deployCommand": "echo ok", "parallel": []any{object{}, object{}}},
		"failed build":        {"templateId": "FROM_UPSTREAM", "deployCommand": "echo ok", "artifactInputs": []any{object{"source": "UPSTREAM"}}, "triggers": []any{object{"kind": "UPSTREAM", "upstreamStatus": "FAILED"}}},
		"missing output":      {"templateId": "BUILD_DISTRIBUTE", "buildCommand": "make", "downstream": []any{object{}}},
		"missing route":       {"templateId": "SPLIT_DEPLOY", "artifactIds": []any{"a"}, "buildCommand": "make", "downstream": []any{object{}}},
	} {
		if err := prepareFlowTemplate(bad); err == nil {
			t.Errorf("accepted %s", reason)
		}
	}
}

func TestSingleFlowTemplates(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := newRuleFixture(t, driver, loc)
		f.base = strings.TrimSuffix(f.base, "triggers") + "draft/templates"
		aid := uuid.NewString()
		f.put(t, "insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at) values(?,?,'web','site','DIRECTORY','','dist',0,0)", aid, f.project)
		preview := func(id string, args object) object {
			t.Helper()
			return f.post(t, "/preview", object{"expectedRevision": 1, "templateId": id, "parameters": args}, 200)
		}
		build := preview("BUILD_ONLY", object{"name": "make", "buildCommand": "make", "artifactIds": []string{aid}})
		nodes := items(at(build, "canvas", "nodes"))
		if len(nodes) != 3 || at(nodes[1], "operation") != "BUILD" || at(items(at(nodes[2], "finish", "artifacts"))[0], "artifactDefinitionId") != aid || build["triggers"] != nil {
			t.Fatal("build-only included deployment or omitted registration", build)
		}
		history := preview("HISTORY_DEPLOY", object{"name": "rollback", "artifactInputs": []object{{"artifactDefinitionId": aid}}, "deployCommand": "test -d dist"})
		nodes = items(at(history, "canvas", "nodes"))
		if len(nodes) != 3 || at(nodes[1], "operation") != "SHELL" || at(items(at(nodes[0], "start", "artifacts"))[0], "source") != "RUN_PARAMETER" || history["triggers"] != nil {
			t.Fatal("missing native history input", history)
		}
		branch := func(name string) object {
			return object{"name": name, "steps": []object{{"kind": "BUILD", "name": name, "command": "make " + name}}}
		}
		parallel := preview("PARALLEL_DEPLOY", object{"name": "release", "parallel": []object{branch("app"), branch("web")}, "steps": []object{{"kind": "CHECK", "name": "test", "command": "make check"}}, "deployCommand": "make deploy"})
		nodes = items(at(parallel, "canvas", "nodes"))
		if len(nodes) != 8 || at(nodes[1], "operation") != "PARALLEL" || at(nodes[4], "operation") != "JOIN" || at(nodes[5], "operation") != "CHECK" || at(nodes[6], "operation") != "SHELL" || len(items(at(parallel, "canvas", "edges"))) != 8 {
			t.Fatal("parallel branches must join before check and deploy", parallel)
		}
		args := object{"name": "release", "buildCommand": "make", "deployCommand": "make deploy", "artifactIds": []any{aid}, "serverIds": []any{f.server}}
		manual := preview("BUILD_DEPLOY", args)
		args["projectId"], args["templateId"] = f.project, "BUILD_DEPLOY"
		if err := prepareFlowTemplate(args); err != nil {
			t.Fatal(err)
		}
		f.q.user = User{ID: "u", Role: "ADMIN"}
		agent, err := (&chatTurn{project: f.project}).graphSuggestion(f.q, args, nil)
		if err != nil {
			t.Fatal(err)
		}
		nodes = items(at(manual, "canvas", "nodes"))
		agentNodes := items(at(agent, "definition", "canvas", "nodes"))
		if len(nodes) != 4 || len(nodes) != len(agentNodes) {
			t.Fatal("inconsistent build & deploy path")
		}
		for i, n := range nodes {
			for _, key := range []string{"type", "operation", "start", "build", "shell", "finish"} {
				if encode(at(n, key)) != encode(at(agentNodes[i], key)) {
					t.Errorf("node %d: inconsistent %s", i, key)
				}
			}
		}
		f.count(t, "execution_graphs where revision=1", 1)
		f.count(t, "execution_graph_triggers", 0)
	})
}
