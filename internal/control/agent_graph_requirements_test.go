package control

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentGraphExplicitCriteria(t *testing.T) {
	text := "只在构建机 A 构建，成功后把镜像部署到 B、C，不能在目标机重新构建。"
	targets := requestedDraftHosts(text)
	if !slices.Equal(targets.build.names, []string{"构建机 A"}) || !slices.Equal(targets.deploy.names, []string{"B", "C"}) {
		t.Fatalf("wrong role assignment: %+v", targets)
	}
	if changed := requestedDraftHosts("在 B 上构建，成功后部署到 C、A"); !slices.Equal(changed.build.names, []string{"B"}) || !slices.Equal(changed.deploy.names, []string{"C", "A"}) {
		t.Fatal(changed)
	}
	for prompt, expected := range map[string][]string{
		text:             {"UPSTREAM_SUCCESS", "NO_BUILD", "UPSTREAM_IMAGE"},
		"只构建，不部署":        {"BUILD", "NO_DEPLOY"},
		"把站点发布到测试环境":     {"ENVIRONMENT"},
		"构建成功后部署":        {"BUILD_BEFORE_DEPLOY"},
		"镜像标签示例为 latest": {},
		"仅手动回滚，使用同一次构建的一份 Compose 清单和两个镜像": {"MANUAL", "HISTORY", "SAME_RUN", "ARTIFACT_KIND", "ARTIFACT_KIND"},
		"只接受 release-* 标签推送触发":             {"TAG"},
		"前后端并行构建后汇合，检查通过后部署":               {"PARALLEL_JOIN", "CHECK_BEFORE_DEPLOY"},
	} {
		var kinds []string
		for _, c := range draftTextCriteria(prompt) {
			kinds = append(kinds, c.Kind)
		}
		if !slices.Equal(kinds, expected) {
			t.Errorf("%s: %v", prompt, kinds)
		}
	}
	if requestedTagPattern("只接受 release-* 标签推送触发") != "release-*" {
		t.Fatal("lost literal scope")
	}
	if !draftAnalysisOnly.MatchString("仅分析，不要创建") || draftAnalysisOnly.MatchString("请起草，不要创建服务") {
		t.Fatal("analysis-only boundary")
	}
}

func TestAgentGraphLocalCorrection(t *testing.T) {
	turn := chatTurn{history: []object{
		{"role": "USER", "content": "生成三个产物"},
		{"role": "USER", "content": "请在 build-01 上构建 main 分支，只构建，保留 Webhook，TOKEN=private-secret"},
		{"role": "ASSISTANT", "content": "加入并行构建和三个镜像"},
	}, text: "改成手动，其他不变"}
	criteria, err := turn.collectDraftCriteria(nil, "", nil, requestedDraftHosts(turn.draftInstructions()[0]))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range criteria {
		kinds = append(kinds, c.Kind)
	}
	if !slices.Equal(kinds, []string{"BUILD", "NO_DEPLOY", "BRANCH", "MANUAL", "SERVERS"}) || strings.Contains(encode(criteria), "private-secret") {
		t.Fatal(criteria)
	}
}

func TestAgentGraphResourceCriteria(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		f.q.user = User{ID: "u", Role: "ADMIN"}
		project, repo, service := uuid.NewString(), uuid.NewString(), uuid.NewString()
		f.put(t, "insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'demo','demo','u',1,1)", project)
		f.put(t, "insert into repositories(id,project_id,name,clone_url,created_at,updated_at) values(?,?,'site','https://example.test/site.git',1,1)", repo, project)
		f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'站点','my-site',1,1)", service, project)
		turn := chatTurn{project: project, text: "请检出仓库 site，绑定服务「站点」，使用变量集「测试」"}
		criteria, err := turn.collectDraftCriteria(f.q, project, nil, draftHostRequest{})
		if err != nil || len(criteria) != 3 || !slices.Equal(criteria[0].IDs, []string{repo}) || !slices.Equal(criteria[1].IDs, []string{service}) || len(criteria[2].IDs) != 0 {
			t.Fatal(criteria, err)
		}
		scopes := map[string]proposalScope{project: {conversationScope: conversationScope{RepositoryIDs: []string{}}}}
		criteria, err = turn.collectDraftCriteria(f.q, project, scopes, draftHostRequest{})
		if err != nil || len(criteria[0].IDs) != 0 || strings.Contains(encode(criteria), repo) {
			t.Fatal("hidden repo", err)
		}
		turn.text = "仅分析，不要生成草稿"
		if proposal, err := turn.graphSuggestion(f.q, object{"name": "bad", "projectId": project, "buildCommand": "make"}, nil); err == nil || proposal != nil {
			t.Fatal("ignored analysis-only request")
		}
	})
}
