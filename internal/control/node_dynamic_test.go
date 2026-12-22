package control

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func dynamicTarget(kind, scope string, tags ...string) object {
	o := object{"typeId": kind}
	if scope != "" {
		o["groupId"] = scope
	}
	if len(tags) > 0 {
		o["tags"] = tags
	}
	return object{"dynamic": o}
}

func TestDynamicSelection(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		f.create("node-types", object{"id": "lamp", "name": "灯", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("power.set")}})
		// Deliberately fill more than three pages with non-matches.
		for i := range 90 {
			f.put(t, "insert into nodes(id,name,type_id,type_version,created_at,updated_at) values(?,?,'lamp',1,0,0)", uuid.NewString(), fmt.Sprintf("A-%02d", i))
		}
		ids := []string{}
		for i := range 12 {
			external := fmt.Sprintf("lamp-%02d", i)
			id := f.device("lamp", external)
			ids = append(ids, id)
			if i == 0 {
				f.socket(id, external, "power.set", "DISPATCH", "RECEIPT")
			} else {
				f.link(id, field(f.gateway, "id"), external)
			}
		}
		slices.Sort(ids)
		bad := func(target object, status int, reason string) {
			t.Helper()
			w := f.call(t, "POST", nodePreviewPath, powerAction(target), nil)
			if w.Code != status || !strings.Contains(w.Body.String(), reason) {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		bad(dynamicTarget("lamp", "", "Z"), 409, "NO_MATCHES")
		bad(dynamicTarget("lamp", ""), 409, "TOO_MANY_TARGETS")
		bad(object{"dynamic": object{"typeId": "lamp", "nodeIds": ids}}, 400, "")
		bad(object{"dynamic": object{"typeId": "lamp"}, "groupId": f.rack["id"]}, 400, "")
		bad(object{"dynamic": object{"typeId": "lamp", "state": "ACTIVE"}}, 400, "")
		input := powerAction(dynamicTarget("lamp", "", "机房", "A", "A"))
		preview := f.previewAction(input)
		if preview["count"] != float64(12) || at(preview, "source", "kind") != "DYNAMIC" || len(items(at(preview, "source", "dynamic", "tags"))) != 2 {
			t.Fatal(preview)
		}
		for i, m := range items(preview["members"]) {
			if at(m, "id") != ids[i] {
				t.Fatal("unstable roster")
			}
		}
		f.put(t, "update nodes set tags_json='[]',revision=revision+1 where id=?", ids[5])
		f.api("POST", nodeExecutePath, confirmAction(preview), 409)
		f.put(t, "update nodes set tags_json=?,state='PAUSED',revision=revision+1 where id=?", encode([]string{"机房", "A"}), ids[5])
		bad(input["target"].(object), 409, "TARGET_NOT_READY")
		f.put(t, "update nodes set state='ACTIVE', revision=revision+1 where id=?", ids[5])
		pair := confirmAction(f.previewAction(input))
		task := field(f.create(nodeExecutePath, pair), "taskId")
		f.device("lamp", "新灯")
		if field(f.create(nodeExecutePath, pair), "taskId") != task {
			t.Fatal("duplicate task")
		}
		f.count(t, "node_action_targets where task_id=?", 12, task)
		f.count(t, "node_action_targets where task_id=? and position>=12", 0, task)
		if at(f.get("tasks/"+task), "nodeAction", "source", "dynamic", "typeId") != "lamp" {
			t.Fatal("missing criteria")
		}
	})
}

func TestDynamicScope(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		group := field(f.rack, "id")
		mixed := field(f.group("混合", f.a, f.server), "id")
		for _, target := range []object{{"groupId": mixed}, dynamicTarget("server", mixed)} {
			f.api("POST", nodePreviewPath, actionInput(target, "server.exec", object{"command": "uname"}), 409)
		}
		f.put(t, "update nodes set tags_json='[]',revision=revision+1 where id=?", f.a)
		root := f.token
		op := f.grantAccount("operator", "OPERATOR", f.project)
		terms := manualGrant("operator", f.a)
		terms.Ref = newResourceRef("NODE_GROUP", group)
		path := f.issueProjectGrant(f.project, terms)
		f.token = op
		input := powerAction(dynamicTarget("plug", group, "A"))
		f.api("POST", nodePreviewPath, input, 403)
		for _, scope := range []string{"", mixed, "fake"} {
			f.api("POST", path+"/actions/preview", powerAction(dynamicTarget("plug", scope, "A")), 403)
		}
		p := obj(f.api("POST", path+"/actions/preview", input, 200))
		if p["count"] != float64(1) || at(items(p["members"])[0], "id") != f.b {
			t.Fatal(p)
		}
		f.token = root
		n := f.device("plug", "新增")
		f.patch("node-groups/"+group, object{"expectedRevision": 1, "name": "机柜更新", "nodeIds": []string{f.a, f.b, n}})
		f.token = op
		f.api("POST", path+"/actions/execute", confirmAction(p), 403)
		f.api("POST", path+"/actions/preview", input, 403)
		f.count(t, "tasks", 0)
	})
}

func TestDynamicRetry(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		task := f.submitAction(powerAction(dynamicTarget("plug", "", "A")))
		f.peer(func(o object) string {
			if o["nodeId"] == f.a {
				return "FAILED"
			}
			return "SUCCESS"
		})
		defer f.worker()()
		f.waitDeviceStatus(task, "PARTIAL_FAILED")
		n := f.device("plug", "新增")
		f.link(n, field(f.gateway, "id"), "added")
		f.api("POST", retryPreviewPath, retryIDs(task, n), 409)
		f.api("POST", retryPreviewPath, retryIDs(task, f.b), 409)
		retry := obj(f.api("POST", retryPreviewPath, retryIDs(task, f.a), 200))
		if retry["count"] != float64(1) || at(retry, "source", "kind") != "DYNAMIC" {
			t.Fatal(retry)
		}
		f.put(t, "update users set role='VIEWER' where id='u'")
		f.api("POST", nodeExecutePath, confirmAction(retry), 403)
		f.count(t, "tasks", 1)
	})
}

func TestDynamicIntersection(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		op := object{"id": "power.offAfter", "version": 1, "operation": "relay.delay", "parameters": object{"minutes": "delay"}}
		f.patch("node-gateways/"+field(f.gateway, "id"), object{"expectedRevision": 1, "operations": []object{gatewayOp(), op}})
		for i, id := range []string{f.a, f.b} {
			path := "nodes/" + id
			f.patch(path, object{"expectedRevision": f.get(path)["revision"], "bindings": []object{{"id": "power.offAfter", "version": 1, "limits": object{"minutes": object{"min": i*30 + 1, "max": i*30 + 30}}}}})
			f.identity(id, "power.offAfter", "RECEIPT", "ISSUE")
		}
		target := dynamicTarget("plug", "", "A")
		w := f.call(t, "POST", nodePreviewPath, actionInput(target, "power.offAfter", object{"minutes": 10}), nil)
		if w.Code != 409 || !strings.Contains(w.Body.String(), "INCOMPATIBLE_PARAMETERS") {
			t.Fatal(w.Code, w.Body.String())
		}
		f.count(t, "tasks", 0)
	})
}
func TestDynamicVersion(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		target := dynamicTarget("plug", "", "A")
		f.previewAction(powerAction(target))
		f.create("node-capabilities", object{"id": "power.set", "version": 2, "name": "第二版", "direction": "ACTION", "batch": true, "state": "PUBLISHED", "permission": "OPERATOR", "adapter": "GATEWAY", "fields": []object{nodeOnField()}})
		c := f.device("plug", "仅支持第二版")
		f.patch("nodes/"+c, object{"expectedRevision": 1, "bindings": []object{{"id": "power.set", "version": 2}}})
		w := f.call(t, "POST", nodePreviewPath, powerAction(target), nil)
		if w.Code != 409 || !strings.Contains(w.Body.String(), "NO_COMMON_ACTION") {
			t.Fatal(w.Code, w.Body.String())
		}
		f.count(t, "tasks", 0)
	})
}
