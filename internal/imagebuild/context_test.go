package imagebuild

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestSealedContext(t *testing.T) {
	dir := t.TempDir()
	put := func(name, value string) {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("Dockerfile", "FROM scratch\nCOPY [\"app/public\", \"/data\"]\n")
	put(".git/config", "private")
	put(".veyops/owner", "private")
	put(".dockerignore", "app/*\n!app/public\n")
	put("app/secret", "private")
	put("app/public", "ok")
	var buf bytes.Buffer
	got, err := Prepare(t.Context(), dir, "Dockerfile", &buf)
	if err != nil || got.Bytes != int64(buf.Len()) || got.Source == "" || bytes.Contains(buf.Bytes(), []byte("private")) {
		t.Fatal(got, err)
	}
	var names []string
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	if !slices.Contains(names, "app/public") || slices.Contains(names, "app/secret") {
		t.Fatal(names)
	}
	put("app/secret", "changed")
	if err = os.Chtimes(filepath.Join(dir, "app/public"), time.Unix(42, 0), time.Unix(42, 0)); err != nil {
		t.Fatal(err)
	}
	repeat, err := Prepare(t.Context(), dir, "Dockerfile", io.Discard)
	if err != nil || got != repeat {
		t.Fatal("timestamp changed context", err)
	}
	put("app/public", "different")
	changed, err := Prepare(t.Context(), dir, "Dockerfile", io.Discard)
	if err != nil || got.Source == changed.Source || got.SHA256 == changed.SHA256 {
		t.Fatal("missed content drift", err)
	}
	put("Dockerfile.dockerignore", "app/*\n")
	if _, err = Prepare(t.Context(), dir, "Dockerfile", io.Discard); err == nil {
		t.Fatal("missing literal COPY")
	}
	put("Dockerfile", "FROM scratch\nRUN --mount=type=secret,id=foo true\n")
	if _, err = Prepare(t.Context(), dir, "Dockerfile", io.Discard); err == nil {
		t.Fatal("unsupported buildkit")
	}
	put("Dockerfile", "FROM scratch\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = Prepare(ctx, dir, "Dockerfile", io.Discard); err == nil {
		t.Fatal("cancel ignored")
	}
}
