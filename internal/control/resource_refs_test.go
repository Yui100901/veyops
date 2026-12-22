package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/google/uuid"
)

func TestResourceProviders(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		id, other := f.server, uuid.NewString()
		f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at)values(?,?,'First','first',1,1),(?,?,'Second','second',1,1)", id, f.project, other, f.project)
		f.put(t, "insert into repositories(id,project_id,name,provider,clone_url,created_at,updated_at)values(?,?,'Source','GITEA','https://example.invalid/old',1,1)", id, f.project)
		f.put(t, "insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,checksum,size_bytes,created_at) values(?,?,?,'FILE','LOCAL_FILE','object',?,7,1)", id, f.project, id, strings.Repeat("a", 64))
		locations := []string{uuid.NewString(), uuid.NewString()}
		for i, s := range []string{id, other} {
			f.put(t, "insert into service_monitors(id,name,revision,project_id,service_id) values(?,'test',1,?,?)", s, f.project, s)
			f.put(t, "insert into service_log_sources(id,monitor_id,service_id,project_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,?,?,'DOCKER','{}',1,1,0,0,0,0)", locations[i], s, s, f.project, id)
			f.put(t, "insert into service_monitor_observations(location_id,status,message,instances_json,config_key,next_at,lease_until) values(?,'RUNNING','',?,'x',0,0)", locations[i], `[{"id":"abc","name":"web","state":"RUNNING"}]`)
		}
		plug := f.device("plug", "A")
		second := f.device("plug", "B")
		group := field(f.group("灯组", plug, second), "id")
		gateway := uuid.NewString()
		f.put(t, "insert into node_gateways(id,name,origin,address,credential_id,status,created_at,updated_at)select ?,'gateway','https://example.invalid','192.168.10.1',credential_id,'ACTIVE',1,1 from servers where id=?", gateway, id)
		for _, n := range []string{plug, second} {
			f.put(t, "insert into node_gateway_devices(node_id,gateway_id,external_id)values(?,?,?)", n, gateway, n)
		}
		refs := []resourceRef{newResourceRef("NODE", id), newResourceRef("SERVICE", id), newResourceRef("ARTIFACT_VERSION", id), newResourceRef("REPOSITORY", id), newResourceRef("CONTAINER", locations[0]+"/abc"), newResourceRef("GATEWAY", gateway), newResourceRef("NODE", plug), newResourceRef("NODE_GROUP", group), newResourceRef("NODE", uuid.NewString()), {Module: "servers", Kind: "SERVER", ID: id}}
		resolve := func() []any {
			return items(obj(f.api("POST", "resources/resolve", object{"refs": refs}, 200))["items"])
		}
		aliases := items(obj(f.api("POST", "resources/resolve", object{"refs": []resourceRef{{Module: "servers", Kind: "SERVER", ID: plug}, {Module: "servers", Kind: "SERVER_GROUP", ID: group}}}, 200))["items"])
		for _, v := range aliases {
			if r := obj(v); r["status"] != "UNAVAILABLE" || r["name"] != nil {
				t.Fatal(aliases)
			}
		}
		got := resolve()
		for i, s := range []string{"#/servers?", "/services?serviceId=", "/artifacts?artifactId=", "/repositories?repositoryId=", "/service-management/", "tab=gateways", "nodeId=", "groupId="} {
			if r := obj(got[i]); r["status"] != "AVAILABLE" || !strings.Contains(field(r, "href"), s) {
				t.Fatal(i, r)
			}
		}
		if len(items(obj(got[0])["related"])) != 4 || len(items(obj(got[5])["related"])) != 2 || len(items(obj(got[7])["related"])) != 2 || obj(got[8])["status"] != "UNAVAILABLE" || obj(got[9])["href"] != obj(got[0])["href"] {
			t.Fatal(got)
		}
		hits := items(f.get("resources/search?q=" + id)["items"])
		n := 0
		for _, hit := range hits {
			ref := obj(obj(hit)["ref"])
			if ref["id"] == id && ref["kind"] == "NODE" {
				n++
			}
		}
		if n != 1 || len(items(f.get("resources/search?kind=CONTAINER&q=web")["items"])) != 2 {
			t.Fatal(hits)
		}
		f.put(t, "update services set archived_at=1 where id=?", id)
		f.put(t, "insert into services(id,project_id,name,slug,created_at,updated_at)values(?,?,'First','third',2,2)", uuid.NewString(), f.project)
		f.put(t, "update service_monitor_observations set instances_json=? where location_id=?", `[{"id":"replacement","name":"web","state":"RUNNING"}]`, locations[0])
		refs[6].Version = 999
		got = resolve()
		if obj(got[1])["status"] != "ARCHIVED" || obj(got[4])["status"] != "UNAVAILABLE" || obj(got[6])["status"] != "VERSION_MISMATCH" || obj(got[2])["status"] != "AVAILABLE" {
			t.Fatal(got)
		}
		f.q.api.Plan, _ = modules.Resolve("core,access,credentials,resources,nodes,servers")
		got = resolve()
		if obj(got[0])["status"] != "AVAILABLE" || obj(got[1])["status"] != "MODULE_DISABLED" || obj(got[1])["name"] != nil || len(items(obj(got[0])["related"])) != 0 {
			t.Fatal(got)
		}
		if len(items(f.get("resources/search?kind=SERVICE&q=First")["items"])) != 0 {
			t.Fatal("disabled service leaked")
		}
		f.api("POST", "resources/resolve", object{"refs": []object{{"module": "nodes", "kind": "SERVICE", "id": id}}}, 400)
	})
}
