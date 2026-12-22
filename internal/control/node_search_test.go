package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/catalog"
)

func TestNodeSearch(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		sensor := f.device("sensor", "温_%度")
		plug := f.device("plug", "插座")
		room := field(f.group("巡检组", sensor, plug, f.server), "id")
		other := field(f.group("供电组", plug), "id")
		reader := catalog.Reader{Store: f.q.api.Database}
		verify := func(term, kind, expected, id string) {
			t.Helper()
			r, e := reader.Search(t.Context(), term, kind)
			if e != nil {
				t.Fatal(e)
			}
			rows := r["items"].([]catalog.Row)
			count := 0
			for _, item := range rows {
				if item["id"] == id {
					count++
					if item["kind"] != expected {
						t.Fatal(item)
					}
				}
			}
			if (expected != "" && count != 1) || (expected == "" && count != 0) {
				t.Fatal(term, kind, expected, id, r)
			}
		}
		verify("温_%", "", "NODE", sensor)
		verify("插座", "NODE", "NODE", plug)
		verify("巡检组", "", "NODE_GROUP", room)
		verify("供电组", "NODE_GROUP", "NODE_GROUP", other)
		verify("巡检组", "SERVER_GROUP", "", room)
		verify(f.server, "", "SERVER", f.server)
		verify(f.server, "NODE", "NODE", f.server)
		f.patch("nodes/"+sensor, object{"state": "PAUSED", "expectedRevision": 1})
		group := f.get("node-groups/" + room)
		members := items(group["members"])
		if len(members) != 3 || at(members[0], "state") != "PAUSED" || at(members[1], "id") != plug || at(members[2], "typeId") != "server" {
			t.Fatal(group)
		}
		f.api("DELETE", "nodes/"+sensor+"?expectedRevision=2", nil, 200)
		verify("温_%", "NODE", "", sensor)
		f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+"u", encode(resourceScope{Restricted: true, Revision: "r1", ServerIDs: []string{f.server}}))
		for _, path := range []string{"nodes?groupId=" + room, "node-groups", "node-groups/" + room} {
			denial := encode(f.api("GET", path, nil, 403))
			if strings.Contains(denial, plug) || strings.Contains(denial, "memberCount") || strings.Contains(denial, "blockedReasons") {
				t.Fatal(denial)
			}
		}
	})
}
