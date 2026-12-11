package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func testArtifactBuilds(t *testing.T, q *request, project, service, newest string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	def, logical, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	put("insert into project_artifact_definitions(id,project_id,slug,kind,description,created_at,updated_at) values(?,?,'release','FILE','',0,0)", def, project)
	defer put("delete from project_artifact_definitions where id=?", def)
	var older string
	if err := q.row("select id from execution_flow_runs where project_id=? and id<>?", project, newest).Scan(&older); err != nil {
		t.Fatal(err)
	}
	physical := object{"kind": "FILE", "sha256": "same-content", "sizeBytes": 0, "fileName": "service.zip"}
	const insert = `insert into artifacts(id,project_id,service_id,artifact_definition_id,logical_artifact_id,graph_run_id,artifact_kind,artifact_type,storage_type,storage_key,physical_json,created_at)
		values(?,?,?,?,?,?,'FILE','FILE','REMOTE_FILE','service.zip',?,?)`
	for _, run := range []string{older, newest} {
		put(insert, uuid.NewString(), project, service, def, logical, run, encode(physical), 1)
	}
	defer put("delete from artifacts where artifact_definition_id=?", def)
	inst := uuid.NewString()
	put(insert, inst, project, service, def, logical, newest, encode(physical), 2)
	put("update execution_flow_runs set flow_name='release!%_x' where id=?", newest)
	filters := "?projectId=" + project + "&serviceId=" + service + "&definitions=" + def + "," + other
	const list = "artifacts/builds"
	page := data(call("GET", list+filters+"&limit=1", nil, 200))
	if len(items(page["items"])) != 1 || page["nextCursor"] != newest || at(items(page["items"])[0], "name") != "release!%_x" {
		t.Fatal(page)
	}
	page = data(call("GET", list+filters+"&limit=1&cursor="+newest, nil, 200))
	if len(items(page["items"])) != 1 || at(items(page["items"])[0], "id") != older || page["nextCursor"] != nil {
		t.Fatal(page)
	}
	page = data(call("GET", list+filters+"&q=%21%25_", nil, 200))
	if len(items(page["items"])) != 1 || at(items(page["items"])[0], "id") != newest {
		t.Fatal(page)
	}
	call("GET", list+filters+"&cursor="+uuid.NewString(), nil, 400)
	call("GET", list+filters+"&limit=0x2", nil, 200)
	call("GET", list+filters+"&limit=1_0", nil, 400)
	call("GET", list+filters+"&limit=1.1", nil, 400)
	call("GET", list+filters+"&purpose=WORKSPACE", nil, 400)
	call("GET", list+"?projectId="+project, nil, 400)
	versions := list + "/" + newest + "/versions"
	read := func() []object {
		t.Helper()
		var out struct{ Data []object }
		if err := json.Unmarshal(call("GET", versions+filters, nil, 200).Body.Bytes(), &out); err != nil || len(out.Data) != 2 || out.Data[1]["definitionId"] != other || out.Data[1]["reason"] != "MISSING" {
			t.Fatal(out, err)
		}
		return out.Data
	}
	if row := read()[0]; row["instanceId"] != inst || row["definitionId"] != def {
		t.Fatal(row)
	}
	put("update artifacts set physical_json=? where id=?", encode(object{"kind": "FILE", "sha256": "other", "sizeBytes": 0, "fileName": "service.zip"}), inst)
	if row := read()[0]; row["reason"] != "AMBIGUOUS" {
		t.Fatal(row)
	}
	put("update artifacts set verification_status='CHANGED' where id=?", inst)
	if row := read()[0]; field(row, "instanceId") == "" || row["instanceId"] == inst {
		t.Fatal(row)
	}
	put("update artifacts set pruned_at=1 where artifact_definition_id=?", def)
	if row := read()[0]; row["reason"] != "MISSING" {
		t.Fatal(row)
	}
	// Historical builds remain in the list after an instance is pruned.
	if rows := items(data(call("GET", list+filters, nil, 200))["items"]); len(rows) != 2 {
		t.Fatal(rows)
	}
	destination := uuid.NewString()
	put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'consumer','consumer',0,0)", destination, project)
	defer put("delete from services where id=?", destination)
	put("insert into project_artifact_definition_services(artifact_definition_id,service_id) values(?,?)", def, destination)
	defer put("delete from project_artifact_definition_services where artifact_definition_id=?", def)
	if rows := items(data(call("GET", list+filters, nil, 200))["items"]); len(rows) != 0 {
		t.Fatal(rows)
	}
	if rows := items(data(call("GET", list+"?projectId="+project+"&serviceId="+destination+"&definitions="+def, nil, 200))["items"]); len(rows) != 2 {
		t.Fatal(rows)
	}
	put("delete from project_artifact_definition_services where artifact_definition_id=?", def)
	put("update services set archived_at=1 where id=?", service)
	defer put("update services set archived_at=null where id=?", service)
	if rows := items(data(call("GET", list+filters, nil, 200))["items"]); len(rows) != 0 {
		t.Fatal(rows)
	}
	call("GET", list+"/"+uuid.NewString()+"/versions"+filters, nil, 404)
}
