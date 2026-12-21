package control

import "testing"

func TestAgentExplicitRoutingNotes(t *testing.T) {
	for _, tc := range []struct{ input, kind string }{
		{"分支路由。dev 走测试链，main 走生产审批，其他分支停止。要求两个入口或条件节点，不用 shell 假装分支。", "BRANCH_ROUTE"},
		{"请按 Git 分支分流，使用独立入口或原生条件节点。", "BRANCH_ROUTE"},
		{"健康检查失败必须使本链失败，仅在失败时触发单独的通知链，无收件人时要求补充。", "FAILURE_NOTIFICATION"},
		{"只在部署失败后触发独立告警执行流。", "FAILURE_NOTIFICATION"},
		{"只在 main 分支构建，失败时退出。", ""},
		{"请不要在失败时触发单独的通知链。", ""},
		{"只在成功时触发独立通知链。", ""},
		{"仅在失败时打印通知链的说明。", ""},
		{"Git 分支路由不用两个入口或条件节点。", ""},
		{"不要按 Git 分支分流，脚本里自行判断。", ""},
		{"根据环境加条件节点，不区分 Git 分支。", ""},
	} {
		var got string
		for _, c := range draftTextCriteria(tc.input) {
			if c.Kind == "BRANCH_ROUTE" || c.Kind == "FAILURE_NOTIFICATION" {
				got += c.Kind
			}
		}
		if got != tc.kind {
			t.Errorf("%s: got %q, want %q", tc.input, got, tc.kind)
		}
	}
}

func TestAgentRouteReceiptEvidence(t *testing.T) {
	node := func(id, op string) object {
		n := (&agentFlow{}).node(op, id)
		n["id"] = id
		return n
	}
	edge := func(a, b string) object { return object{"from": a, "to": b} }
	c := object{"nodes": []any{node("a", "START"), node("cmd", "SHELL"), node("end", "END"), node("b", "START"), node("stop", "END")},
		"edges":     []any{edge("a", "cmd"), edge("cmd", "end"), edge("b", "stop")},
		"endpoints": []any{object{"startId": "a", "endId": "end"}, object{"startId": "b", "endId": "stop"}}}
	check := func(kind, expect string, rules ...object) {
		t.Helper()
		review := newDraftReview(c, rules, nil, nil, nil)
		r := review.check(draftCriterion{Kind: kind})
		if r.Status != expect || r.Detail == "" || expect == "PENDING" && len(r.Evidence) == 0 {
			t.Errorf("%s want %s got %+v", kind, expect, r)
		}
	}
	fail := func(from, to, status string) object {
		return object{"flowId": to, "kind": "UPSTREAM", "upstreamFlowId": from, "upstreamStatus": status}
	}
	push := func(to, ref string) object {
		return object{"flowId": to, "kind": "WEBHOOK", "repositoryId": "repo", "ref": "refs/heads/" + ref}
	}
	const notify = "FAILURE_NOTIFICATION"
	const route = "BRANCH_ROUTE"
	check(notify, "MISSING")
	for _, rule := range []object{fail("a", "b", "SUCCESS"), fail("b", "a", "FAILED"), fail("a", "a", "FAILED"), fail("a", "unknown", "FAILED"), fail("a", "b", "ANY")} {
		check(notify, "MISSING", rule)
	}
	check(notify, "MISSING", fail("a", "b", "FAILED"), push("b", "main"))
	check(notify, "PENDING", fail("a", "b", "FAILED"))
	check(route, "MISSING", fail("a", "b", "SUCCESS"))
	check(route, "MISSING", push("a", "dev"), push("a", "main"))
	check(route, "MISSING", push("a", "dev"), push("b", "dev"))
	check(route, "PENDING", push("a", "dev"), push("b", "main"))
	g := agentFlow{}
	start := g.add("START", "start")
	if err := g.routeByVariable(object{
		"parameterKey": "BRANCH", "defaultValue": "dev",
		"cases":    []any{object{"name": "dev", "value": "dev", "command": "true"}},
		"fallback": object{"name": "stop", "command": "false"},
	}, object{}); err != nil {
		t.Fatal(err)
	}
	end := g.add("END", "end")
	c, err := g.canvas()
	if err != nil {
		t.Fatal(err)
	}
	check(route, "PENDING")
	c["edges"] = append(items(c["edges"]), edge(field(start, "id"), field(end, "id")))
	check(route, "MISSING") // A straight path bypasses the condition.
}
