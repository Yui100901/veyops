package control

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func testRetiredArchives(t *testing.T, q *request, project, service string) {
	root := t.TempDir()
	t.Setenv("DATA_DIR", root)
	dir := filepath.Join(root, "artifacts")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	add := func(path string, pruned any) string {
		id := uuid.NewString()
		put("insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,created_at,pruned_at,checksum,size_bytes) values(?,?,?,'FILE','LOCAL_FILE',?,0,?,?,8)", id, project, service, path, pruned, fmt.Sprintf("%x", sha256.Sum256([]byte("retained"))))
		t.Cleanup(func() { put("delete from artifacts where id=?", id) })
		return id
	}
	key := uuid.NewString() + ".tar.gz"
	old := add("/archives/"+key, 1)
	peer := add(`C:\history\`+key, nil)
	path := filepath.Join(dir, key)
	if err := os.WriteFile(path, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	sweep := q.api.RetiredArchiveSweep()
	check := func(at int64, wantError bool) {
		t.Helper()
		if err := sweep(t.Context(), at); (err != nil) != wantError {
			t.Fatalf("scan at %d: %v", at, err)
		}
	}
	stamp := func(id string) int64 {
		t.Helper()
		var at int64
		if err := q.row("select coalesce(archive_deleted_at,0) from artifacts where id=?", id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	check(2, false)
	put("update artifacts set pruned_at=1,lifecycle_state='CLEANING' where id=?", peer)
	check(3, false)
	if data, err := os.ReadFile(path); string(data) != "retained" || err != nil || stamp(old) != 0 {
		t.Fatal("shared archive changed", err)
	}
	put("update artifacts set lifecycle_state='ACTIVE' where id=?", peer)
	if err := os.WriteFile(path, []byte("replaced"), 0600); err != nil {
		t.Fatal(err)
	}
	put("update artifacts set checksum=null,size_bytes=null where id in (?,?)", old, peer)
	check(4, true)
	if _, err := os.Stat(path); err != nil || stamp(old) != 0 || stamp(peer) != 0 {
		t.Fatal("archive without recorded identity was removed", err)
	}
	put("update artifacts set checksum=?,size_bytes=8 where id in (?,?)", fmt.Sprintf("%x", sha256.Sum256([]byte("retained"))), old, peer)
	check(4, true)
	if stamp(old) != 0 {
		t.Fatal("replaced file was removed")
	}
	if err := os.WriteFile(path, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	check(4, false)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) || stamp(old) != 4 || stamp(peer) != 4 {
		t.Fatal("retired group not reconciled", err)
	}

	missing := add(uuid.NewString()+".tar.gz", 1)
	key = uuid.NewString() + ".tar.gz"
	link := add(key, 1)
	target := filepath.Join(root, "outside")
	if err := os.WriteFile(target, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, key)); err != nil {
		t.Fatal(err)
	}
	check(5, true)
	if stamp(missing) != 5 || stamp(link) != 0 {
		t.Fatal("lost recovery state")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "untouched" {
		t.Fatal("unsafe file touched", err)
	}
	if err := os.Remove(filepath.Join(dir, key)); err != nil {
		t.Fatal(err)
	}
	check(6, false)
	if stamp(link) != 6 || stamp(missing) != 5 || stamp(old) != 4 {
		t.Fatal("replay changed committed receipts")
	}
}
