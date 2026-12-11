package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testProjectReads(t *testing.T, q *request, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	project := data(call("POST", "projects", object{"name": "read fixture", "slug": "read-fixture", "services": []object{{"name": "app", "slug": "app", "addresses": []object{{"name": "web", "url": "https://site.test/app"}}}}}, 201))
	p := field(project, "id")
	service := field(project["services"].([]any)[0].(object), "id")
	path := "projects/" + p
	svcPath := path + "/services/" + service
	var list struct{ Data []object }
	if err := json.Unmarshal(call("GET", "projects?include=addresses", nil, 200).Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range list.Data {
		if row["id"] == systemProject {
			t.Fatal("internal project exposed")
		}
		if row["id"] != p {
			continue
		}
		found = true
		if row["serviceCount"] != float64(1) || row["addresses"].([]any)[0].(object)["serviceId"] != service {
			t.Fatal(row)
		}
	}
	if !found {
		t.Fatal("project missing from list")
	}
	if detail := data(call("GET", path, nil, 200)); len(detail["deploymentTargets"].([]any)) != 0 || len(detail["recentDeployments"].([]any)) != 0 {
		t.Fatal(detail)
	}
	put := func(s string, args ...any) {
		t.Helper()
		if _, err := q.exec(s, args...); err != nil {
			t.Fatal(err)
		}
	}
	put(`insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values(?,?,1,1,'{}',0,?)`, uuid.NewString(), p, user)
	var newest string
	for i := 0; i < 2; i++ {
		newest = uuid.NewString()
		put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at) values(?,?,?,1,'f','release',?,?,'h','h','{}','RUNNING',?)`, newest, p, p, user, newest, i)
		put(`insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,log,dispatch_json) values(?,?,'n','build','BUILD',1,'PENDING','',?)`, uuid.NewString(), newest, encode(object{"serviceId": service}))
	}
	t.Run("build and version choices", func(t *testing.T) { testArtifactBuilds(t, q, p, service, newest, call, data) })
	if m := data(call("GET", path+"/recent-service-graph-runs", nil, 200)); m[service].(object)["id"] != newest {
		t.Fatal(m)
	}
	if err := json.Unmarshal(call("GET", svcPath+"/recent-graph-runs", nil, 200).Body.Bytes(), &list); err != nil || len(list.Data) != 2 || list.Data[0]["id"] != newest {
		t.Fatal(list.Data, err)
	}
	call("GET", svcPath+"/recent-deployments", nil, 200)
	call("GET", svcPath+"/recent-deployments?environmentId="+uuid.NewString(), nil, 404)
	call("GET", path+"/services/"+uuid.NewString()+"/recent-graph-runs", nil, 404)
	if inv := data(call("GET", path+"/resource-references", nil, 200)); inv["servers"] == nil || inv["references"] == nil {
		t.Fatal(inv)
	}
	put("update services set archived_at=1 where id=?", service)
	call("DELETE", path, nil, 200)
	call("GET", path, nil, 404)
	c := data(call("GET", path+"/delivery-context", nil, 200))
	if c["archived"] != true || c["archivedServices"].([]any)[0].(object)["id"] != service {
		t.Fatal(c)
	}
}
