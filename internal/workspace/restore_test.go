package workspace

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceRestore(t *testing.T) {
	ctx := t.Context()
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "ok"), []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	tree, err := Directory(ctx, source, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	makeArchive := func(entries ...tar.Header) []byte {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		tw := tar.NewWriter(z)
		for _, h := range entries {
			if err := tw.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			if h.Size > 0 {
				if _, err := tw.Write([]byte("content")); err != nil {
					t.Fatal(err)
				}
			}
		}
		if tw.Close() != nil || z.Close() != nil {
			t.Fatal("archive")
		}
		return b.Bytes()
	}
	h := tar.Header{Name: "./ok", Size: 7, Mode: 0600}
	valid := makeArchive(h)
	archive, err := File(ctx, bytes.NewReader(valid))
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "fresh")
	if err = Restore(ctx, bytes.NewReader(valid), dest, archive, tree, false); err != nil {
		t.Fatal(err)
	}
	if Restore(ctx, bytes.NewReader(valid), dest, archive, tree, false) == nil {
		t.Fatal("reused existing directory")
	}
	if data, err := os.ReadFile(filepath.Join(dest, "ok")); err != nil || string(data) != "content" {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		data        []byte
		sum, digest Digest
	}{
		{valid, Digest{strings.Repeat("0", 64), archive.SizeBytes}, tree},
		{valid, archive, Digest{strings.Repeat("0", 64), tree.SizeBytes}},
		{valid[:len(valid)-1], Digest{}, tree},
		{makeArchive(h, h), Digest{}, tree},
		{makeArchive(tar.Header{Name: "../escape", Size: 7}), Digest{}, tree},
		{makeArchive(tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "../escape"}, h), Digest{}, tree},
		{makeArchive(tar.Header{Name: "alias", Typeflag: tar.TypeLink, Linkname: "./ok"}, h), Digest{}, tree},
	} {
		parent := t.TempDir()
		if err = Restore(ctx, bytes.NewReader(tc.data), filepath.Join(parent, "fresh"), tc.sum, tc.digest, true); err == nil {
			t.Fatal("invalid archive accepted")
		}
		if _, err = os.Stat(filepath.Join(parent, "escape")); !os.IsNotExist(err) {
			t.Fatal("boundary crossed")
		}
	}
}
