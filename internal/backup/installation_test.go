package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/Yui100901/veyops/internal/store"
)

func TestInstallationBackup(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	target := func() Config {
		dir := t.TempDir()
		return Config{DataDir: dir, Client: "sqlite", Location: filepath.Join(dir, "app.db"), Key: make([]byte, 32)}
	}
	source := target()
	db, err := store.Open(ctx, "sqlite", source.Location, false)
	must(err)
	_, err = db.Exec("create table kysely_migration(name text primary key); insert into kysely_migration values ('legacy')")
	must(err)
	must(db.Close())

	// A pre-platform backup still restores without silently adding a manifest.
	bundle := func() string { return filepath.Join(t.TempDir(), "bundle") }
	old := bundle()
	_, err = Create(ctx, source, old)
	must(err)
	legacy := target()
	_, err = Restore(ctx, legacy, old)
	must(err)
	if _, err = os.Lstat(filepath.Join(legacy.DataDir, "modules.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected installation file on legacy restore")
	}

	spec, err := modules.NewInstallation("monitor")
	must(err)
	raw, err := json.MarshalIndent(spec, "", "  ")
	must(err)
	const file = "modules.json"
	path := filepath.Join(source.DataDir, file)
	must(os.WriteFile(path, raw, 0600))
	must(os.WriteFile(filepath.Join(source.DataDir, ".env"), []byte("ignored"), 0600))
	saved := bundle()
	m, err := Create(ctx, source, saved)
	must(err)
	if len(m.Files) != 2 || m.Files[1].Path != file {
		t.Fatal("expected only database and installation file", m.Files)
	}
	_, err = Verify(ctx, saved, source.Key)
	must(err)
	must(Archive(ctx, saved, source.Key, io.Discard))

	dst := target()
	restored := filepath.Join(dst.DataDir, file)
	must(os.WriteFile(restored, []byte("occupied"), 0600))
	if _, err = Restore(ctx, dst, saved); err == nil {
		t.Fatal("overwrote installation")
	}
	got, err := os.ReadFile(restored)
	must(err)
	if string(got) != "occupied" {
		t.Fatal("changed existing installation")
	}
	must(os.Remove(restored))
	// Even a valid replacement with the same selections must fail verification.
	must(os.WriteFile(filepath.Join(saved, file), append(bytes.Clone(raw), '\n'), 0600))
	if _, err = Verify(ctx, saved, source.Key); err == nil {
		t.Fatal("verified changed installation")
	}
	if _, err = Restore(ctx, dst, saved); err == nil {
		t.Fatal("restored changed installation")
	}
	must(os.WriteFile(filepath.Join(saved, file), raw, 0600))
	_, err = Restore(ctx, dst, saved)
	must(err)
	got, err = os.ReadFile(restored)
	must(err)
	if !bytes.Equal(raw, got) {
		t.Fatal("installation changed on restore")
	}
	info, err := os.Stat(restored)
	must(err)
	if info.Mode().Perm()&0077 != 0 {
		t.Fatal("installation restored with broad permissions")
	}

	reject := func() {
		t.Helper()
		out := bundle()
		if _, err := Create(ctx, source, out); err == nil {
			t.Fatal("published invalid module configuration")
		}
		if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("published incomplete backup")
		}
	}
	must(os.WriteFile(path, []byte("{}"), 0600))
	reject()
	must(os.Remove(path))
	must(os.Symlink(restored, path))
	reject()
	must(os.Remove(path))
	must(os.Mkdir(path, 0700))
	reject()
	if allowed(file+"/extra") || allowed("modules.json.old") || allowed(".env") {
		t.Fatal("expanded backup root allowlist")
	}
}
