package control

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func (f *nodeFixture) group(name string, ids ...string) object {
	f.t.Helper()
	return f.create("node-groups", object{"name": name, "nodeIds": append([]string{}, ids...)})
}
func TestNodeGroups(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		a, b, s := f.device("plug", "A"), f.device("plug", "B"), f.device("sensor", "01")
		empty := f.group("空")
		mixed := f.group("机房", f.server, s, a, b, a, s)
		power := f.group("供电", b, a)
		if empty["composition"] != "EMPTY" || mixed["composition"] != "MIXED" || len(items(mixed["types"])) != 3 || power["composition"] != "SINGLE_TYPE" || encode(mixed["nodeIds"]) != encode([]string{f.server, s, a, b}) {
			t.Fatal(mixed, power)
		}
		if v := f.get("nodes/" + a); len(items(v["groups"])) != 2 {
			t.Fatal(v)
		}
		if v := f.get("nodes?groupId=" + field(mixed, "id") + "&categoryId=iot&typeId=plug"); v["total"] != float64(2) {
			t.Fatal(v)
		}
		legacy := items(f.api("GET", "server-groups", nil, 200))
		if len(legacy) != 1 || at(legacy[0], "id") != empty["id"] {
			t.Fatal(legacy)
		}
		for _, g := range []object{mixed, power} {
			p := "server-groups/" + field(g, "id")
			f.api("GET", p, nil, 409)
			f.api("GET", p+"/project-references", nil, 409)
			f.api("PATCH", p, object{"name": "旧版", "serverIds": []string{f.server}}, 409)
			f.api("DELETE", p, nil, 409)
			f.count(t, "server_group_members where group_id=?", 0, g["id"])
			if v := f.get("node-groups/" + field(g, "id")); encode(v) != encode(g) {
				t.Fatal(v, g)
			}
		}
		f.patch("nodes/"+s, object{"state": "PAUSED", "expectedRevision": 1})
		path := "node-groups/" + field(mixed, "id")
		if v := f.get(path); v["composition"] != "MIXED" || v["memberCount"] != float64(4) {
			t.Fatal(v)
		}
		f.api("DELETE", "nodes/"+s+"?expectedRevision=2", nil, 200)
		v := f.get(path)
		if v["memberRevision"] != float64(2) || v["memberCount"] != float64(3) {
			t.Fatal(v)
		}
		f.api("PATCH", path, object{"name": "更改", "expectedRevision": 1, "nodeIds": []string{a, b}}, 409)
		f.api("PATCH", path, object{"name": "更改", "expectedRevision": 2, "nodeIds": []string{s, b}}, 400)
		if got := f.get(path); encode(got) != encode(v) {
			t.Fatal(got)
		}
		v = f.patch(path, object{"name": "调整", "expectedRevision": 2, "nodeIds": []string{a, b}})
		if v["composition"] != "SINGLE_TYPE" || v["memberRevision"] != float64(3) {
			t.Fatal(v)
		}
		v = f.patch(path, object{"name": "调整", "expectedRevision": 3, "nodeIds": []string{b, a}})
		v = f.patch(path, object{"name": "重命名", "expectedRevision": 4, "nodeIds": []string{b, a}})
		if v["memberRevision"] != float64(4) || v["revision"] != float64(5) || encode(v["nodeIds"]) != encode([]string{b, a}) {
			t.Fatal(v)
		}
		if got := findObject(items(f.api("GET", "node-groups", nil, 200)), "id", field(v, "id")); encode(got) != encode(v) {
			t.Fatal(got)
		}
		f.api("DELETE", path+"?expectedRevision=5", nil, 200)
		f.get("nodes/" + a)
		f.count(t, "node_group_members where group_id=?", 0, mixed["id"])
		old := f.create("server-groups", object{"name": "服务器", "serverIds": []string{f.server}})
		id := field(old, "id")
		f.get("server-groups/" + id)
		f.patch("node-groups/"+id, object{"name": "混合", "expectedRevision": 1, "nodeIds": []string{f.server, a}})
		f.api("PATCH", "server-groups/"+id, object{"name": "过期", "serverIds": []string{f.server}}, 409)
		f.patch("node-groups/"+id, object{"name": "恢复", "expectedRevision": 2, "nodeIds": []string{f.server}})
		f.patch("server-groups/"+id, object{"name": "旧版编辑", "serverIds": []string{f.server}})
		f.put(t, "insert into configuration_baselines(group_id,version,current_version,baseline_json) values(?,1,1,'{}')", id)
		f.api("DELETE", "server-groups/"+id, nil, 409)
		f.api("DELETE", "node-groups/"+id+"?expectedRevision=4", nil, 409)
		f.count(t, "configuration_baselines where group_id=?", 1, id)
		f.count(t, "node_group_members where group_id=?", 1, id)
		f.count(t, "audit_logs where action='node-group.create'", 3)
	})
}
func TestNodeGroupLimits(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		ids := make([]string, 101)
		for i := range ids {
			ids[i] = uuid.NewString()
			f.put(t, "insert into nodes(id,name,type_id,type_version,created_at,updated_at) values(?,?,'sensor',1,0,0)", ids[i], fmt.Sprint(i))
		}
		g := f.group("100", append(slices.Clone(ids[:100]), ids[12])...)
		id := field(g, "id")
		if len(items(g["nodeIds"])) != 100 {
			t.Fatal(g["memberCount"])
		}
		if w := f.call(t, "PATCH", "node-groups/"+id, object{"name": "101", "nodeIds": ids, "expectedRevision": 1}, nil); w.Code != 400 || !strings.Contains(w.Body.String(), "100") {
			t.Fatal(w)
		}
		f.count(t, "node_group_members where group_id=?", 100, id)
		f.count(t, "server_groups where id=? and member_revision=1 and revision=1", 1, id)
		statuses := make(chan int, 2)
		for _, list := range [][]string{ids[:1], ids[1:3]} {
			go func() {
				statuses <- f.call(t, "PATCH", "node-groups/"+id, object{"name": "并发", "nodeIds": list, "expectedRevision": 1}, nil).Code
			}()
		}
		a, b := <-statuses, <-statuses
		if !(a == 200 && b == 409 || a == 409 && b == 200) {
			t.Fatal(a, b)
		}
		f.count(t, "server_groups where id=? and member_revision=2 and revision=2", 1, id)
	})
}
