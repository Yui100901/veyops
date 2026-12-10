package control

import (
	"github.com/google/uuid"
	"testing"
)

func checkProtectionSchedule(t *testing.T, q *request, project, service, source, owner string) {
	storage := uuid.NewString()
	at := now()
	put := func(query string, args ...any) {
		t.Helper()
		if _, e := q.exec(query, args...); e != nil {
			t.Fatal(e)
		}
	}
	put("insert into servers(id,name,host,port,username,created_at,updated_at) values(?,?,?,22,'ops',?,?)", storage, "test-vault", "vault", at, at)
	var credential string
	if e := q.row("select credential_id from servers where id=?", source).Scan(&credential); e != nil {
		t.Fatal(e)
	}
	target := func(id string) object {
		return object{"id": id, "name": id, "host": id, "port": 22, "username": "test", "hostKeyFingerprint": "saved", "credentialId": credential, "credentialNonce": "fixture"}
	}
	c := object{"source": object{"target": target(source)}, "storage": object{"target": target(storage)}, "cron": "*/5 * * * *", "timeZone": "UTC", "retentionDays": 7}
	put("insert into service_protection_configs(service_id,project_id,config_json,owner_id,next_at,revision,cleanup_at,updated_at) values(?,?,?,?,?,1,?,?)", service, project, encode(c), owner, at, at, at)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- q.api.AdvanceProtection(t.Context(), at) }()
	}
	for range 2 {
		if e := <-done; e != nil {
			t.Fatal(e)
		}
	}
	var jobs int
	var next, cleanup int64
	if e := q.row("select count(*) from service_protection_jobs where service_id=?", service).Scan(&jobs); e != nil || jobs != 1 {
		t.Fatal("duplicate scheduled task or empty cleanup", jobs, e)
	}
	if e := q.row("select next_at,cleanup_at from service_protection_configs where service_id=?", service).Scan(&next, &cleanup); e != nil || next <= at || cleanup != at+86400000 {
		t.Fatal(next, cleanup, e)
	}
}
