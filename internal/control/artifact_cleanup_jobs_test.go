package control

import (
	"github.com/google/uuid"
	"net/http/httptest"
	"testing"
)

func testCleanupJob(t *testing.T, q *request, project, user string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := q.exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	job, service, logical := uuid.NewString(), uuid.NewString(), uuid.NewString()
	path := "artifact-retention/jobs/" + job
	call("GET", path, nil, 404)
	call("POST", path+"/retry", nil, 404)
	exec("insert into artifact_cleanup_jobs(id,request_key,request_hash,requested_by,created_at) values(?,?,?,?,0)", job, job, "test", user)
	empty := data(call("GET", path, nil, 200))
	if empty["status"] != "COMPLETE" || len(empty["instances"].([]any)) != 0 || empty["requestedBy"] != user {
		t.Fatal(empty)
	}
	exec("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'queue','queue',0,0)", service, project)
	const archive, dir = "cleanup-a", "cleanup-b"
	add := func(id, key string, physical any, status string) {
		exec("insert into artifacts(id,logical_artifact_id,project_id,service_id,artifact_type,storage_type,storage_key,physical_json,created_at) values(?,?,?,?,'FILE','LOCAL_FILE',?,?,0)", id, logical, project, service, key, physical)
		exec("insert into artifact_cleanup_items(job_id,instance_id,artifact_id,group_key,action,status,attempts,cycle_attempts,updated_at) values(?,?,?,?,'REMOVE',?,4,3,0)", job, id, logical, id, status)
	}
	add(archive, `C:\archive\`+uuid.NewString()+".tar.gz", nil, "RETRY")
	add(dir, "external", encode(object{"location": "SERVER_PATH", "owner": "EXTERNAL", "path": "/demo", "ownerToken": "internal"}), "RUNNING")
	pending := data(call("GET", path, nil, 200))
	instances := pending["instances"].([]any)
	a, b := obj(instances[0]), obj(instances[1])
	if pending["status"] != "RUNNING" || a["instanceId"] != archive || a["artifactId"] != logical || a["ownership"] != "MANAGED" || a["location"] != "BUILDER_PATH" || b["path"] != "/demo" || b["location"] != "SERVER_PATH" || b["ownership"] != "EXTERNAL" {
		t.Fatal(pending)
	}
	for _, key := range []string{"physical_json", "ownerToken", "storage_key", "archive_key"} {
		if _, ok := b[key]; ok {
			t.Fatal(b)
		}
	}
	exec("update artifact_cleanup_items set status='RETAINED' where job_id=? and instance_id=?", job, dir)
	if v := data(call("GET", path, nil, 200)); v["status"] != "RETRY" {
		t.Fatal(v)
	}
	for range 2 {
		retried := data(call("POST", path+"/retry", nil, 201))
		a = obj(retried["instances"].([]any)[0])
		if retried["status"] != "PENDING" || a["retryAt"] == nil || a["attempts"] != float64(4) || obj(retried["instances"].([]any)[1])["status"] != "RETAINED" {
			t.Fatal(retried)
		}
	}
	var cycles, audits int
	var authorized string
	if err := q.row("select i.cycle_attempts,j.authorized_by,(select count(*) from audit_logs where resource_id=j.id and action='artifact.cleanup.retry') from artifact_cleanup_items i join artifact_cleanup_jobs j on j.id=i.job_id where i.job_id=? and i.instance_id=?", job, archive).Scan(&cycles, &authorized, &audits); err != nil || cycles != 0 || authorized != user || audits != 1 {
		t.Fatal(cycles, authorized, audits, err)
	}
	exec("delete from artifact_cleanup_jobs where id=?", job)
	exec("delete from artifacts where logical_artifact_id=?", logical)
	exec("delete from services where id=?", service)
}
