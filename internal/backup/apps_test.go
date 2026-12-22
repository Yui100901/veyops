package backup

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/google/uuid"
)

func TestApplicationBackup(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testApplicationBackup(t, "sqlite", filepath.Join(t.TempDir(), "source.db"), func() {})
	})
	if dsn := os.Getenv("VEYOPS_TEST_POSTGRES_URL"); dsn != "" {
		t.Run("postgres", func(t *testing.T) {
			admin, err := store.Open(t.Context(), "postgres", dsn, false)
			if err != nil {
				t.Fatal(err)
			}
			defer admin.Close()
			schema := "backup_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			u, err := url.Parse(dsn)
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			q.Set("options", "-c search_path="+schema)
			u.RawQuery = q.Encode()
			if _, err = admin.Exec("create schema " + schema); err != nil {
				t.Fatal(err)
			}
			defer admin.Exec("drop schema " + schema + " cascade")
			testApplicationBackup(t, "postgres", u.String(), func() {
				if _, err := admin.Exec("drop schema " + schema + " cascade; create schema " + schema); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func testApplicationBackup(t *testing.T, driver, location string, reset func()) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	source := Config{DataDir: t.TempDir(), Client: driver, Location: location, Key: make([]byte, 32)}
	db, err := store.Open(ctx, driver, location, false)
	must(err)
	defer db.Close()
	for _, file := range []string{"baseline/" + driver + ".sql", "testdata/nodes-v1.sql"} {
		raw, err := os.ReadFile(filepath.Join("..", "store", file))
		must(err)
		_, err = db.Exec(string(raw))
		must(err)
	}
	must(db.Migrate(ctx))
	v, err := secrets.New(source.Key)
	must(err)
	sealed := make([]byte, secrets.PackageHeaderSize+1024+16)
	must(v.SealPackage(sealed))
	id := uuid.NewString()
	name := appDirectory + "/" + id + ".veyapp"
	_, err = db.Exec(db.Bind("insert into docker_app_packages(id,bytes,name,actor_id,signature,summary_json,created_at) values(@id,@size,'app','actor','unsigned','{}',0)", "id", "size"), id, len(sealed))
	must(err)
	src := filepath.Join(source.DataDir, name)
	work := filepath.Join(source.DataDir, appDirectory, "work-secret")
	must(os.MkdirAll(work, 0700))
	must(os.WriteFile(filepath.Join(work, id+".veyapp"), []byte("plaintext"), 0600))
	must(os.WriteFile(filepath.Join(source.DataDir, appDirectory, uuid.NewString()+".veyapp"), sealed, 0600))
	must(os.WriteFile(src, sealed, 0600))
	bundle := filepath.Join(t.TempDir(), "signed")
	m, err := Create(ctx, source, bundle)
	must(err)
	if len(m.Files) != 2 || m.Files[1].Path != name {
		t.Fatal("unexpected files", m.Files)
	}
	_, err = Verify(ctx, bundle, source.Key)
	must(err)
	must(Archive(ctx, bundle, source.Key, io.Discard))
	if driver == "sqlite" {
		must(os.Remove(src))
		reject := func() {
			t.Helper()
			target := filepath.Join(t.TempDir(), "bundle")
			if _, err := Create(ctx, source, target); err == nil {
				t.Fatal("accepted missing, linked or invalid application package")
			}
			if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("published incomplete backup")
			}
		}
		reject()
		must(os.Symlink(filepath.Join(work, id+".veyapp"), src))
		reject()
		must(os.Remove(src))
		must(os.WriteFile(src, make([]byte, len(sealed)), 0600))
		reject()
	}
	must(db.Close())
	reset()
	dst := Config{Client: driver, Location: location, DataDir: t.TempDir(), Key: source.Key}
	if driver == "sqlite" {
		dst.Location = filepath.Join(dst.DataDir, "target.db")
	}
	path := filepath.Join(dst.DataDir, name)
	must(os.Mkdir(filepath.Dir(path), 0700))
	must(os.WriteFile(path, []byte("occupied"), 0600))
	if _, err = Restore(ctx, dst, bundle); err == nil {
		t.Fatal("overwrote existing package")
	}
	got, err := os.ReadFile(path)
	must(err)
	if string(got) != "occupied" {
		t.Fatal("changed existing package")
	}
	must(os.Remove(path))
	saved := filepath.Join(bundle, name)
	corrupt := bytes.Clone(sealed)
	corrupt[len(corrupt)-1] ^= 1
	must(os.WriteFile(saved, corrupt, 0600))
	if _, err = Verify(ctx, bundle, source.Key); err == nil {
		t.Fatal("verified corrupt package")
	}
	if _, err = Restore(ctx, dst, bundle); err == nil {
		t.Fatal("restored corrupt package")
	}
	must(os.WriteFile(saved, sealed, 0600))
	_, err = Restore(ctx, dst, bundle)
	must(err)
	got, err = os.ReadFile(path)
	must(err)
	if !bytes.Equal(got, sealed) {
		t.Fatal("package changed on restore")
	}
	restored, err := store.Open(ctx, driver, dst.Location, false)
	must(err)
	defer restored.Close()
	must(restored.Migrate(ctx))
	var matches int
	must(restored.QueryRow(`select count(*) from task_targets t join nodes n on n.id=t.server_id join servers s on s.id=n.server_id
	join ai_action_proposals a on a.task_id=t.task_id where t.task_id='task' and t.server_name_snapshot='Before removal'
	and n.state='REMOVED' and s.host_key_fingerprint='accepted' and s.credential_id=t.credential_id_snapshot and a.confirmed_by='user'`).Scan(&matches))
	if matches != 1 {
		t.Fatal("history or SSH identity lost after restore")
	}
	_, err = v.OpenPackage(got)
	must(err)
}

func TestApplicationBackupPaths(t *testing.T) {
	name := uuid.NewString() + ".veyapp"
	for _, path := range []string{"work-temp/" + name, "../" + name, name + ".partial", "other.veyapp", "key", strings.ToUpper(name)} {
		if allowed(appDirectory + "/" + path) {
			t.Fatal("invalid manifest path accepted", path)
		}
	}
}
