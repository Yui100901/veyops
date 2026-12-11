package control

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func testFleetReads(t *testing.T, q *request, host, actor string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	var newest string
	for i := range 61 {
		id := uuid.NewString()
		exec("insert into docker_fleet_batches(id,kind,actor,options,created_at,expires_at,attempt) values(?,'EXPORT',?,'{}',?,0,1)", id, actor, 1000+i)
		defer exec("delete from docker_fleet_batches where id=?", id)
		newest = id
	}
	var list struct{ Data []object }
	if err := json.Unmarshal(call("GET", "docker-fleet", nil, 200).Body.Bytes(), &list); err != nil || len(list.Data) != 60 {
		t.Fatal("batch list", len(list.Data), err)
	}
	for i, row := range list.Data {
		if len(row) != 4 || row["kind"] != "EXPORT" || row["attempt"] != float64(1) || row["created_at"] != float64(1060-i) || field(row, "id") == "" {
			t.Fatal(row)
		}
	}

	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	item, task, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	key := "logs/2026/12/" + task + ".log"
	exec("insert into users(id,username,password_hash,role,created_at,updated_at) values(?,'fleet-export-owner','x','OPERATOR',0,0)", other)
	defer exec("delete from users where id=?", other)
	exec("insert into tasks(id,task_type,status,created_by,payload_json,log_file_key,created_at,updated_at) values(?,'DOCKER_FLEET','SUCCESS',?,'{}',?,0,0)", task, other, key)
	defer exec("delete from tasks where id=?", task)
	exec("insert into docker_fleet_items(id,batch_id,server_id,name,item_kind,plan,status,message,task_id,attempt,observed_at) values(?,?,?,'images','set','{}','DONE','',?,1,0)", item, newest, host, task)
	url := "docker-fleet/items/" + item + "/download"
	get := func(status int) *httptest.ResponseRecorder { return call("GET", url, nil, status) }
	get(409)
	file := filepath.Join(dir, key+".image.tar.gz")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	get(404)
	bytes := []byte{0x1f, 0x8b, 0, 0xff}
	if err := os.WriteFile(file, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	r := get(200)
	if r.Body.String() != string(bytes) || r.Header().Get("Content-Type") != "application/gzip" || r.Header().Get("Content-Length") != "4" || r.Header().Get("Content-Disposition") != `attachment; filename="images-`+item+`.tar.gz"` {
		t.Fatal(r.Header())
	}
	exec("update users set role='OPERATOR' where id=?", actor)
	defer exec("update users set role='ADMIN' where id=?", actor)
	get(403)
	exec("update tasks set created_by=? where id=?", actor, task)
	get(200)
	call("GET", "docker-fleet", nil, 200)
	exec("update docker_fleet_items set item_kind='volume' where id=?", item)
	get(404)
	exec("update docker_fleet_items set item_kind='set',status='RUNNING' where id=?", item)
	get(404)
	exec("update docker_fleet_items set status='DONE' where id=?", item)
	exec("update tasks set status='FAILED' where id=?", task)
	get(404)
	exec("update users set role='VIEWER' where id=?", actor)
	get(403)
	call("GET", "docker-fleet", nil, 403)
}
