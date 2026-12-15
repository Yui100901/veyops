package control

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAgentPlanBranch(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		q := f.q
		q.user = User{ID: "u", Role: "OPERATOR"}
		turn := chatTurn{text: "生成运维链，按系统分支检查，汇合后主机检查失败仍继续"}
		cond := object{"targetFact": "OS", "cases": []any{object{"name": "Debian", "value": "debian", "command": "uname -r"}}, "fallback": object{"name": "其他", "command": "uname -s"}}
		post := object{"name": "核对主机", "command": "hostname", "timeout": float64(6), "failurePolicy": "CONTINUE"}
		args := object{"name": "巡检", "condition": cond, "steps": []any{post, object{"name": "结束检查", "command": "uptime"}}}
		draft := func(o object) (any, error) { return turn.readTool(q, suggestPlanTool, o) }
		verify := func(fact, value string) {
			t.Helper()
			cond["targetFact"] = fact
			obj(items(cond["cases"])[0])["value"] = value
			result, err := draft(args)
			if err != nil || at(result, "draftOnly") != true {
				t.Fatal(err, result)
			}
			flow, err := selectedPlanFlow(obj(at(result, "definition")))
			if err != nil {
				t.Fatal(err)
			}
			chain, err := canvasCommands(flow, nil)
			if err != nil {
				t.Fatal(err)
			}
			nodes := items(chain["nodes"])
			if len(nodes) != 8 || findObject(nodes, "type", "CONDITION")["fact"] != fact || findObject(nodes, "type", "JOIN") == nil {
				t.Fatal(chain)
			}
			host := findObject(nodes, "command", "hostname")
			if host["failurePolicy"] != "CONTINUE" || host["timeout"] != float64(6) || findObject(nodes, "command", "uptime")["failurePolicy"] != nil {
				t.Fatal(nodes)
			}
			links := items(chain["edges"])
			split := findObject(nodes, "type", "CONDITION")["id"]
			match, other := 0, 0
			for _, e := range links {
				if at(e, "from") == split {
					if at(e, "when") == value {
						match++
					} else if at(e, "when") == nil {
						other++
					}
				}
			}
			if match != 1 || other != 1 {
				t.Fatal(links)
			}
		}
		verify("OS", "debian")
		verify("PACKAGE_MANAGER", "apt-get")
		if _, err := draft(object{"name": "仅按系统分支", "condition": cond}); err != nil {
			t.Fatal(err)
		}
		hint := func(o object) {
			t.Helper()
			_, err := draft(o)
			var h draftInputHint
			if !errors.As(err, &h) || strings.Contains(err.Error(), "private-input") {
				t.Fatalf("wanted static hint, got %v", err)
			}
		}
		for _, text := range []string{"运维方案，失败后停止", "运维方案，别在失败后继续", "生成运维方案", "运维方案，出错后继续？禁止继续"} {
			turn.text = text
			hint(args)
		}
		post["failurePolicy"] = "STOP"
		for _, bad := range []object{
			{"operationPlanId": uuid.NewString(), "name": "mix", "steps": args["steps"]},
			{"name": "bad", "osRequirements": []any{"Linux"}, "steps": args["steps"]},
			{"name": "bad", "steps": []any{object{"name": "test", "command": "hostname", "timeout": "private-input"}}},
			{"name": "bad", "steps": []any{object{"name": "test", "command": "  "}}},
			{"name": "bad", "steps": []any{object{"name": "test", "command": "set -eo pipefail\nhostname"}}},
			{"name": "bad", "condition": object{"targetFact": "HOST", "cases": cond["cases"], "fallback": cond["fallback"]}},
			{"name": "bad", "condition": object{"targetFact": "OS", "cases": cond["cases"]}},
			{"name": "bad", "condition": object{"targetFact": "PACKAGE_MANAGER", "cases": []any{object{"name": "a", "value": "unknown", "command": "uname"}}, "fallback": cond["fallback"]}},
		} {
			hint(bad)
		}
		turn.page = object{"kind": "COMMAND_TARGETS", "serverIds": []any{}}
		args["serverIds"] = []any{uuid.NewString()}
		for _, role := range []string{"OPERATOR", "VIEWER"} {
			q.user.Role = role
			_, err := draft(args)
			var h draftInputHint
			if err == nil || errors.As(err, &h) {
				t.Fatal("unexpected access or hint for target outside scope", role, err)
			}
		}
	})
}

func TestAgentPlanScopeGuidance(t *testing.T) {
	for _, x := range []struct {
		text string
		want bool
	}{{"按系统分支生成运维链", true}, {"帮我写个巡检方案", true}, {"并行构建前后端，登记镜像", false}, {"查看项目", false}} {
		turn := chatTurn{text: x.text}
		if turn.operationPlanContext() != x.want {
			t.Fatal(x.text)
		}
		schema := encode(agentPlanSchema(x.want))
		if strings.Contains(schema, "targetFact") != x.want || strings.Contains(schema, "failurePolicy") != x.want {
			t.Fatal(schema)
		}
	}
}
