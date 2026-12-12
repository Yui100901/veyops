package control

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Yui100901/veyops/internal/imagearchive"
)

func savedImage(t *testing.T, tag, arch string, compress bool) []byte {
	t.Helper()
	config := []byte(encode(object{"os": "linux", "architecture": arch, "rootfs": object{"type": "layers", "diff_ids": []string{}}}))
	name := fmt.Sprintf("%x.json", sha256.Sum256(config))
	manifest := []byte(encode([]object{{"Config": name, "Layers": []string{}, "RepoTags": []string{tag}}}))
	var b bytes.Buffer
	var dst io.Writer = &b
	var gz *gzip.Writer
	if compress {
		gz = gzip.NewWriter(&b)
		dst = gz
	}
	w := tar.NewWriter(dst)
	for k, v := range map[string][]byte{name: config, "manifest.json": manifest} {
		if err := w.WriteHeader(&tar.Header{Name: k, Mode: 0600, Size: int64(len(v))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(v); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if compress {
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

func TestImageImportHTTP(t *testing.T) { controlDatabases(t, testImageImportHTTP) }
func testImageImportHTTP(t *testing.T, driver, location string) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	f := setupImageHTTP(t, driver, location)
	base := "servers/" + f.server + "/imports/"
	preview := func(data []byte, status int) object {
		t.Helper()
		return f.post(t, base+"preview", "application/octet-stream", bytes.NewReader(data), status)
	}
	confirm := func(id string, status int) object {
		t.Helper()
		return f.post(t, base+id+"/confirm", "", nil, status)
	}
	data := savedImage(t, "offline:v2", "amd64", true)
	f.put(t, "update users set role='VIEWER'")
	preview(data, 403)
	f.put(t, "update users set role='OPERATOR'")
	f.post(t, base+"preview", "application/json", bytes.NewReader(data), 415)
	preview([]byte("not a tar"), 400)
	if f.probes.Load() != 0 {
		t.Fatal("contacted Engine for invalid request")
	}
	for _, invalid := range [][]byte{savedImage(t, "offline:v2", "arm64", false), savedImage(t, "shop:v1", "amd64", false)} {
		p := preview(invalid, 201)
		if p["canImport"] != false || len(items(p["issues"])) == 0 {
			t.Fatal("wanted preview conflict", p)
		}
		confirm(field(p, "uploadId"), 409)
	}
	p := preview(data, 201)
	id := field(p, "uploadId")
	if id == "" || p["canImport"] != true || p["targetPlatform"] != "linux/amd64" || len(items(p["images"])) != 1 || field(p, "checksum") != fmt.Sprintf("%x", sha256.Sum256(data)) {
		t.Fatal("invalid preview", p)
	}
	f.post(t, "servers/"+f.dest+"/imports/"+id+"/confirm", "", nil, 404)
	f.put(t, "update users set role='VIEWER'")
	confirm(id, 403)
	f.put(t, "update users set role='OPERATOR'")
	f.replaced.Store(true)
	confirm(id, 409)
	f.replaced.Store(false)
	f.put(t, "update servers set username='new-user' where id=?", f.server)
	confirm(id, 409)
	f.put(t, "update servers set username='ops' where id=?", f.server)
	altered := bytes.Clone(data)
	altered[len(altered)/2] ^= 1
	if err := os.WriteFile(filepath.Join(dir, "image-imports", id+".tar"), altered, 0600); err != nil {
		t.Fatal(err)
	}
	confirm(id, 409)
	var n int
	if err := f.q.row("select count(*) from tasks").Scan(&n); err != nil || n != 0 {
		t.Fatal("created task for rejected import", n, err)
	}

	id = field(preview(data, 201), "uploadId")
	var wg sync.WaitGroup
	replies := make([]*httptest.ResponseRecorder, 3)
	for i := range replies {
		wg.Go(func() {
			req := httptest.NewRequest("POST", prefix+"images/"+base+id+"/confirm", nil)
			req.AddCookie(&http.Cookie{Name: "veyops_session", Value: f.token})
			replies[i] = httptest.NewRecorder()
			f.router.ServeHTTP(replies[i], req)
		})
	}
	wg.Wait()
	res := confirm(id, 201)
	if len(items(res["tasks"])) != 1 {
		t.Fatal(res)
	}
	task := obj(items(res["tasks"])[0])
	for _, r := range replies {
		var reply struct{ Data object }
		if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &reply) != nil || encode(reply.Data) != encode(res) {
			t.Fatal("concurrent retry returned different result", r.Code, r.Body.String(), res)
		}
	}
	action := f.load(t, task)
	if action.Operation != "IMPORT" || action.Reference != "offline:v2" || action.EngineIDs[f.server] != f.server || len(action.Archive.Images) != 1 || action.ImageID != action.Archive.Images[0].ImageID {
		t.Fatal(action)
	}
	if _, err := os.Stat(filepath.Join(dir, "image-imports", id+".tar")); !os.IsNotExist(err) {
		t.Fatal("staging file was not released", err)
	}
	for _, sql := range []string{"select count(*) from tasks", "select count(*) from audit_logs where action='image.import'", "select count(*) from task_targets"} {
		if err := f.q.row(sql).Scan(&n); err != nil || n != 1 {
			t.Fatal("expected single admission", sql, n, err)
		}
	}
	var logKey string
	if err := f.q.row("select log_file_key from tasks where id=?", task["id"]).Scan(&logKey); err != nil {
		t.Fatal(err)
	}
	file, err := imagearchive.VerifiedUpload(t.Context(), dir, field(task, "id"), logKey, action.Archive.Checksum, action.Archive.SizeBytes)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if got, e := io.ReadAll(file); e != nil || !bytes.Equal(got, data) {
		t.Fatal("worker upload mismatch", e)
	}
	f.put(t, "update tasks set deleted_at=? where id=?", now(), task["id"])
	confirm(id, 410)
}
