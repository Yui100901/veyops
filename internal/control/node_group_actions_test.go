package control

import (
	"slices"
	"testing"
)

func TestNodeGroupEligibility(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		a, b := f.device("plug", "A"), f.device("plug", "B")
		allow := func(id string, revision int, bindings ...object) {
			t.Helper()
			f.patch("nodes/"+id, object{"expectedRevision": revision, "bindings": bindings})
		}
		allow(a, 1, nodeRef("power.offAfter"))
		g := f.group("供电", a, b)
		path := "node-groups/" + field(g, "id")
		if g["composition"] != "SINGLE_TYPE" || len(items(g["commonActions"])) != 1 || at(items(g["commonActions"])[0], "id") != "power.set" || encode(g["blockedReasons"]) != `["TARGET_NOT_READY"]` {
			t.Fatal(g)
		}
		timer := func(min, max int) object {
			return object{"id": "power.offAfter", "version": 1, "limits": object{"minutes": object{"min": min, "max": max}}}
		}
		allow(b, 1, timer(1, 30))
		g = f.get(path)
		action := findObject(items(g["commonActions"]), "id", "power.offAfter")
		if action == nil || at(items(action["fields"])[0], "max") != float64(30) || at(items(action["fields"])[0], "min") != float64(1) {
			t.Fatal(g)
		}
		f.create("node-capabilities", object{"id": "power.set", "version": 2, "name": "新版", "direction": "ACTION", "batch": true, "state": "PUBLISHED", "permission": "ADMIN", "adapter": "GATEWAY", "fields": []object{nodeOnField()}})
		allow(b, 2, object{"id": "power.set", "version": 2})
		if v := f.get(path); len(items(v["commonActions"])) != 1 || at(items(v["commonActions"])[0], "id") != "power.offAfter" {
			t.Fatal(v)
		}
		allow(a, 2, timer(31, 60))
		if v := f.get(path); encode(v["blockedReasons"]) != `["INCOMPATIBLE_PARAMETERS"]` {
			t.Fatal(v)
		}
		local := nodeActionDef("local")
		local["batch"] = false
		f.create("node-capabilities", local)
		f.create("node-types", object{"id": "aux", "name": "单控", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("local")}})
		f.create("node-types", object{"id": "switch", "name": "另一类型", "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef("power.set")}})
		another := f.device("switch", "开关")
		for _, example := range []struct {
			group  object
			reason string
		}{
			{f.group("空组"), "EMPTY_GROUP"},
			{f.group("同动作异类型", a, another), "MIXED_TYPES"},
			{f.group("只上报", f.device("sensor", "温湿度计")), "NO_COMMON_ACTION"},
			{f.group("不支持批量", f.device("aux", "单控")), "NO_COMMON_ACTION"},
		} {
			if example.group["canControl"] != false || !slices.Contains(items(example.group["blockedReasons"]), any(example.reason)) {
				t.Fatal(example)
			}
		}
		f.patch("nodes/"+another, object{"state": "PAUSED", "expectedRevision": 1})
		mixed := f.group("一号机房", f.server, another)
		if filtered := f.get("nodes?categoryId=compute&groupId=" + field(mixed, "id")); filtered["total"] != float64(1) || mixed["composition"] != "MIXED" {
			t.Fatal(filtered, mixed)
		}
		web := f.group("Web", f.server)
		other := f.group("交集", f.server)
		if web["canControl"] != true || len(items(web["commonActions"])) != 1 {
			t.Fatal(web)
		}
		valid := f.create("commands/preview", object{"groupIds": []any{web["id"], other["id"]}})
		if valid["count"] != float64(1) || at(items(valid["targets"])[0], "id") != f.server {
			t.Fatal(valid)
		}
		for _, bad := range []any{g["id"], mixed["id"], f.group("未配置")["id"]} {
			f.api("POST", "commands/preview", object{"groupIds": []any{web["id"], bad}}, 400)
		}
		f.count(t, "tasks", 0)
		f.put(t, "update users set role='VIEWER'")
		if v := f.get("node-groups/" + field(web, "id")); v["canControl"] != false || encode(v["blockedReasons"]) != `["FORBIDDEN"]` {
			t.Fatal(v)
		}
	})
}

func TestNodeSharedInput(t *testing.T) {
	opts := func(values ...string) []nodeField {
		return []nodeField{{Key: "level", Label: "档位", Type: "enum", Options: values, Required: true}}
	}
	left := opts("2", "1", "3")
	both, ok := intersectNodeFields(left, opts("1", "2"))
	if !ok || !slices.Equal(both[0].Options, []string{"2", "1"}) || len(left[0].Options) != 3 {
		t.Fatal(both)
	}
	if _, ok = intersectNodeFields(both, opts("3")); ok {
		t.Fatal("accepted disjoint enum")
	}
	b := nodeBinding{nodeCapability: nodeCapability{ID: "level", Version: 1, Direction: "ACTION", Fields: left, Batch: true, State: "PUBLISHED"}, Enabled: true, CanControl: true, Ready: true}
	c := b
	c.Fields = opts("1", "2")
	bindings := map[string][]nodeBinding{"a": {b}, "b": {c}}
	g := nodeGroup{Composition: "SINGLE_TYPE", NodeIDs: []string{"a", "b"}}
	g.evaluate(bindings, nil)
	if !g.CanControl || len(g.CommonActions) != 1 {
		t.Fatal(g)
	}
	if _, err := validateNodeInputs(bindings, g.NodeIDs, g.CommonActions[0].nodeCapability, object{"level": "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := validateNodeInputs(bindings, g.NodeIDs, b.nodeCapability, object{"level": "3"}); err == nil {
		t.Fatal("skipped second member validation")
	}
	bindings["b"][0].Ready = false
	if _, err := validateNodeInputs(bindings, g.NodeIDs, g.CommonActions[0].nodeCapability, object{"level": "1"}); err == nil {
		t.Fatal("skipped unready member")
	}
}
