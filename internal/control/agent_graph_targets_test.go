package control

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentGraphNamedTarget(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, cred := uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		f.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x','hidden-nonce','x','u',0,0)", cred)
		add := func(name string) string {
			id := uuid.NewString()
			f.put(t, "insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,?,?,'ops',?,'fp',0,0)", id, name, id+".invalid", cred)
			return id
		}
		id, other := add("build-01"), add("build-010")
		generate := func(prompt string, scopes map[string]proposalScope, ids ...any) object {
			t.Helper()
			turn := chatTurn{project: project, text: prompt}
			args := object{"name": "build", "projectId": project, "serverIds": append([]any{}, ids...), "buildCommand": "make"}
			out, err := turn.graphSuggestion(f.q, args, scopes)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(encode(out), "hidden-nonce") || strings.Contains(encode(out), ".invalid") {
				t.Fatal("leaked target")
			}
			return out
		}
		for _, prompt := range []string{"请在 build-01 上检出并构建", "在服务器「build-01」上轮询", "在build-01上构建"} {
			out := generate(prompt, nil)
			start := obj(items(at(out, "definition", "canvas", "nodes"))[0])
			if encode(at(start, "start", "execution", "serverIds")) != encode([]string{id}) || encode(at(out, "binding", "serverIds")) != encode([]string{id}) {
				t.Errorf("missing exact target for %s", prompt)
			}
			before := out["resourceKey"]
			f.put(t, "update servers set host_key_fingerprint=? where id=?", uuid.NewString(), id)
			grant, err := f.q.agentGraphGrant(project, ownedConversation{project: project}, obj(out["binding"]), nil)
			if err != nil || grant.key == before {
				t.Fatal("target revision not pinned", err)
			}
		}
		for _, prompt := range []string{"不要在 build-01 上构建", "在 build 上检出", "只在测试环境构建", "例如在 build-01 上构建", "运行时选择服务器，在 build-01 上构建", "分别生成两条执行链，在 build-01 上构建", "在 build-01 上构建，在 build-010 上部署"} {
			if out := generate(prompt, nil); len(items(at(out, "binding", "serverIds"))) != 0 {
				t.Errorf("unexpected inference for %s", prompt)
			}
		}
		for _, key := range []string{"", project} {
			scopes := map[string]proposalScope{key: {conversationScope: conversationScope{ServerIDs: []string{other}}}}
			if out := generate("在 build-01 上检出", scopes); strings.Contains(encode(out), id) || strings.Contains(encode(out), "build-01") {
				t.Error("leaked restricted server")
			}
		}
		turn := chatTurn{project: project, text: "不要在 build-01 上构建"}
		if _, err := turn.graphSuggestion(f.q, object{"name": "build", "projectId": project, "serverIds": []any{id}, "buildCommand": "make"}, nil); err == nil {
			t.Error("model supplied an explicitly excluded build server")
		}
		generate("不要在 build-01 上构建，请在 build-010 上构建", nil, other)
		grant := graphGrant{serverNames: map[string]string{id: "build-01", other: "build-010"}}
		args := object{"downstream": []any{object{"serverIds": []any{id}}}}
		if grant.checkExcludedHosts("禁止部署到服务器「build-01」", args, []string{other}) == nil || grant.checkExcludedHosts("不要在 build-01 上构建", args, []string{other}) != nil {
			t.Error("excluded hosts must be checked in their own stage")
		}
		add("build-01")
		for _, prompt := range []string{"在 build-01 上检出", "在 build 上构建", "发布到测试环境", "运行时选择服务器"} {
			turn := chatTurn{project: project, text: prompt}
			args := object{"name": "build", "projectId": project, "serverIds": []any{other}, "buildCommand": "make"}
			if _, err := turn.graphSuggestion(f.q, args, nil); err == nil {
				t.Errorf("accepted guessed target for %s", prompt)
			}
		}
		if out := generate("在 build-01 上构建", nil); len(items(at(out, "binding", "serverIds"))) != 0 {
			t.Fatal("ambiguous name selected")
		}
	})
}
