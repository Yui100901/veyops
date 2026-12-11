package control

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testArtifactDownload(t *testing.T, q *request, project, service string, call func(string, string, object, int) *httptest.ResponseRecorder) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("DATA_DIR", root)
	dir := filepath.Join(root, "artifacts")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := uuid.NewString()
	key := uuid.NewString() + ".tar.gz"
	payload := []byte{31, 139, 0, 0, 255, 13, 10}
	checksum := fmt.Sprintf("%x", sha256.Sum256(payload))
	record := func(sql string, args ...any) { put("update artifacts set "+sql+" where id=?", append(args, id)...) }
	put("insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,checksum,size_bytes,source_commit,created_at) values(?,?,?,'FILE','LOCAL_FILE',?,?,?,?,0)", id, project, service, `C:\old\archives\`+key, checksum, len(payload), strings.Repeat("a", 40))
	defer put("delete from artifacts where id=?", id)
	get := func(status int) *httptest.ResponseRecorder {
		return call("GET", "artifacts/"+id+"/download", nil, status)
	}
	get(404)
	if err := os.WriteFile(filepath.Join(dir, key), payload, 0600); err != nil {
		t.Fatal(err)
	}
	r := get(200)
	if r.Body.String() != string(payload) || r.Header().Get("Cache-Control") != "private, no-store" || r.Header().Get("Content-Type") != "application/gzip" || r.Header().Get("Content-Length") != "7" || r.Header().Get("X-Artifact-SHA256") != checksum || r.Header().Get("Content-Disposition") != `attachment; filename="veyops-aaaaaaaaaaaa-`+id+`.tar.gz"` {
		t.Fatal(r.Header(), r.Body.Bytes())
	}
	record("size_bytes=?", 1)
	get(409)
	record("size_bytes=null,checksum=?", strings.Repeat("1", 64))
	get(409)
	image := id + "-" + uuid.NewString() + ".tar"
	if err := os.Rename(filepath.Join(dir, key), filepath.Join(dir, image)); err != nil {
		t.Fatal(err)
	}
	record("storage_type='REGISTRY_IMAGE',archive_key=?,checksum=null,source_commit=null", image)
	r = get(200)
	if r.Body.String() != string(payload) || r.Header().Get("Content-Type") != "application/x-tar" || r.Header().Get("X-Artifact-SHA256") != "" {
		t.Fatal(r.Header())
	}
	record("pruned_at=1")
	get(404)
	record("pruned_at=null,lifecycle_state='DELETED'")
	get(404)
	record("lifecycle_state='ACTIVE',archive_key=?", key)
	if err := os.Symlink(image, filepath.Join(dir, key)); err != nil {
		t.Fatal(err)
	}
	get(404)
	record("archive_key=?", image)
	if err := os.Rename(dir, dir+"-previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"-previous", dir); err != nil {
		t.Fatal(err)
	}
	get(404)
}
