package control

import (
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestAgentPlanSuggestions(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := setupChat(t, driver, loc)
		q := f.q
		q.user = User{ID: "u", Role: "OPERATOR"}
		turn := chatTurn{}
		id := uuid.NewString()
		f.put(t, "insert into operation_plans(id,name,description,category,enabled,current_version,created_by,created_at,updated_at) values(?,'Health','','CUSTOM',1,1,'u',1,1)", id)
		f.put(t, "insert into operation_plan_versions(id,plan_id,version,schema_version,definition_json,created_by,created_at) values(?,?,1,1,?,'u',1)", uuid.NewString(), id, encode(object{"steps": []any{object{"command": "sensitive-body"}}}))
		out, err := turn.readTool(q, suggestPlanTool, object{"operationPlanId": id})
		if err != nil || at(out, "plan", "id") != id || strings.Contains(encode(out), "sensitive-body") {
			t.Fatal(out, err)
		}
		args := object{"name": "运行检查", "steps": []any{object{"name": "检测", "command": "uname -s"}, object{"name": "核对状态", "command": "true", "timeout": float64(40)}}}
		out, err = turn.readTool(q, suggestPlanTool, args)
		if err != nil || at(out, "type") != "OPERATION_PLAN" || at(out, "draftOnly") != true || len(items(at(out, "definition", "canvas", "nodes"))) != 4 {
			t.Fatal(out, err)
		}
		if _, err = compilePlanCanvas(obj(at(out, "definition"))); err != nil {
			t.Fatal(err)
		}
		for _, cmd := range []string{"echo password=example", "  ", "echo Authorization: Bearer example"} {
			unsafe := object{"name": "bad", "steps": []any{object{"name": "step", "command": cmd}}}
			if _, err = turn.readTool(q, suggestPlanTool, unsafe); err == nil {
				t.Error("accepted invalid step")
			}
		}
		turn.page = object{"kind": "COMMAND_TARGETS", "serverIds": []any{uuid.NewString()}}
		args["serverIds"] = []any{uuid.NewString()}
		if _, err = turn.readTool(q, suggestPlanTool, args); err == nil {
			t.Error("outside command target selection")
		}
		delete(args, "serverIds")
		q.user.Role = "VIEWER"
		if _, err = turn.readTool(q, suggestPlanTool, args); err == nil {
			t.Error("viewer may not draft a plan")
		}
	})
}
