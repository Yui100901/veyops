package control

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentGraphReuseMatchingArtifact(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "OPERATOR"}
		pid, other := uuid.NewString(), uuid.NewString()
		file, image, shadow := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1),(?,'other','other','u',1,1)", pid, other)
		f.put(t, `insert into project_artifact_definitions(id,project_id,name,slug,kind,description,relative_path,created_at,updated_at)
			values(?,?,'result','report','FILE','','result.txt',1,1),(?,?,'runtime','demo/image','DOCKER_IMAGE','',null,1,1),(?,?,'result','report','FILE','','result.txt',1,1)`,
			file, pid, image, pid, shadow, other)
		turn := chatTurn{project: pid}
		create := func(spec []object, extra object, scope map[string]proposalScope) (object, error) {
			args := object{"projectId": pid, "name": "demo", "buildCommand": "make", "newArtifacts": spec}
			for k, v := range extra {
				args[k] = v
			}
			input, _ := parseObject(encode(args))
			receipt, err := turn.graphSuggestion(f.q, input, scope)
			if err != nil {
				return nil, err
			}
			return parseObject(encode(receipt))
		}
		output := object{"name": "result", "slug": "report", "kind": "FILE", "relativePath": "./result.txt"}
		history := object{"name": "runtime", "slug": "demo/image", "kind": "DOCKER_IMAGE", "source": "RUN_PARAMETER"}
		proposal, err := create([]object{output, history, {"name": "extra", "slug": "extra", "kind": "FILE", "relativePath": "extra.txt"}}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		def := obj(proposal["definition"])
		nodes := items(at(def, "canvas", "nodes"))
		outputs := items(at(nodes[len(nodes)-1], "finish", "artifacts"))
		inputs := items(at(nodes[0], "start", "artifacts"))
		newDefs := items(at(def, "proposedArtifacts"))
		if len(outputs) != 2 || at(outputs[0], "artifactDefinitionId") != file || len(inputs) != 1 || at(inputs[0], "artifactDefinitionId") != image || at(inputs[0], "source") != "RUN_PARAMETER" ||
			len(newDefs) != 1 || at(newDefs[0], "slug") != "extra" || strings.Contains(encode(proposal), shadow) {
			t.Fatal("inconsistent output or history binding", encode(def))
		}
		b := obj(proposal["binding"])
		if len(items(b["artifactIds"])) != 2 {
			t.Fatal("missing IDs", b)
		}
		owner := ownedConversation{project: pid}
		grant, err := f.q.agentGraphGrant(pid, owner, b, nil)
		if err != nil || grant.key != proposal["resourceKey"] {
			t.Fatal("unusable receipt", err)
		}
		denied := map[string]proposalScope{pid: {conversationScope: conversationScope{DeniedActions: []string{"list_project_resources"}}}}
		if _, err = f.q.agentGraphGrant(pid, owner, b, denied); err == nil {
			t.Error("policy change ignored")
		}
		for _, change := range []object{{"name": "private-marker"}, {"relativePath": "elsewhere"}, {"kind": "DIRECTORY"}} {
			in := selectFields(output, "name", "slug", "relativePath", "kind")
			for k, v := range change {
				in[k] = v
			}
			_, err = create([]object{in}, nil, nil)
			var hint draftInputHint
			if !errors.As(err, &hint) || !strings.Contains(hint.Error(), "list_project_resources") || strings.Contains(hint.Error(), file) || strings.Contains(hint.Error(), "private-marker") {
				t.Error("unsafe or missing collision hint", err)
			}
		}
		invisible, err := create([]object{output}, nil, denied)
		if err != nil || strings.Contains(encode(invisible), file) || len(items(at(invisible, "definition", "proposedArtifacts"))) != 1 {
			t.Fatal("read policy bypass", err)
		}
		if _, err = create([]object{output, output}, nil, nil); err == nil {
			t.Error("duplicate proposal")
		}
		if _, err = create([]object{output}, object{"artifactIds": []string{file}}, nil); err == nil {
			t.Error("explicit and implicit duplicate")
		}
		unrelated, err := create([]object{{"name": "result", "slug": "different", "kind": "FILE", "relativePath": "result.txt"}}, nil, nil)
		if err != nil || strings.Contains(encode(unrelated), file) {
			t.Error("reused by path only", err)
		}
		var count int
		if err = f.q.row("select count(*) from project_artifact_definitions").Scan(&count); err != nil || count != 3 {
			t.Error("draft wrote definitions", err, count)
		}
		f.put(t, "update project_artifact_definitions set relative_path='changed.txt',updated_at=2 where id=?", file)
		if changed, err := f.q.agentGraphGrant(pid, owner, b, nil); err != nil || changed.key == grant.key {
			t.Error("stale receipt after change", err)
		}
	})
}
