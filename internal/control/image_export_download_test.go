package control

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testImageExportDownload(t *testing.T, q *request, owner string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	task, server, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	imageID := "sha256:" + strings.Repeat("c", 64)
	key := "logs/2026/12/" + task + ".log"
	payload := object{"imageOperation": object{"imageId": imageID, "reference": "org/app:release", "source": object{"id": server}, "destination": "DOWNLOAD"}}
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values(?,'img-export-owner','x','OPERATOR',0,0)", other)
	defer put("delete from users where id=?", other)
	put("insert into tasks(id,name,task_type,status,payload_json,created_by,log_file_key,created_at,updated_at) values(?,'export','IMAGE_OPERATION','SUCCESS',?,?,?,0,0)", task, encode(payload), other, key)
	defer put("delete from tasks where id=?", task)
	url := "images/exports/" + task + "/"
	get := func(code int) *httptest.ResponseRecorder { return call("GET", url+server, nil, code) }
	get(409)
	if _, err := os.Stat(filepath.Join(dir, "logs")); !os.IsNotExist(err) {
		t.Fatal("download created missing directory", err)
	}
	file := filepath.Join(dir, key+".image.tar.gz")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	get(404)
	if err := os.WriteFile(file, []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	r := get(200)
	if r.Body.String() != "archive" || r.Header().Get("Content-Length") != "7" || r.Header().Get("Content-Type") != "application/gzip" || r.Header().Get("Content-Disposition") != `attachment; filename="org-app-release-cccccccccccc.tar.gz"` {
		t.Fatal(r.Header())
	}
	put("update users set role='OPERATOR' where id=?", owner)
	defer put("update users set role='ADMIN' where id=?", owner)
	get(403)
	put("update tasks set created_by=? where id=?", owner, task)
	get(200)
	call("GET", url+uuid.NewString(), nil, 404)
	if err := os.Link(file, file+".part"); err != nil {
		t.Fatal(err)
	}
	get(409)
	put("update tasks set status='RUNNING' where id=?", task)
	get(404)
	put("update tasks set status='SUCCESS',log_file_key=? where id=?", "logs/2026/12/"+other+".log", task)
	get(404)
	put("update users set role='VIEWER' where id=?", owner)
	get(403)
}
