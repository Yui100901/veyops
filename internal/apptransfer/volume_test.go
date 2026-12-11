package apptransfer

import (
	"archive/tar"
	"bytes"
	"io"
	"testing"
)

func TestEmptyVolumeEvidence(t *testing.T) {
	archive := func(entries ...tar.Header) []byte {
		t.Helper()
		var buf bytes.Buffer
		w := tar.NewWriter(&buf)
		for _, h := range entries {
			if err := w.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			if h.Size > 0 {
				if _, err := io.CopyN(w, bytes.NewReader([]byte("x")), h.Size); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	root := tar.Header{Name: "./", Typeflag: tar.TypeDir}
	file := tar.Header{Name: "marker", Typeflag: tar.TypeReg, Size: 1}
	good := archive(root)
	for name, tc := range map[string]struct {
		b    []byte
		want bool
	}{
		"empty tar": {archive(), true}, "root": {good, true}, "file": {archive(root, file), false},
		"truncated": {good[:len(good)-512], false}, "zero bytes": {nil, false}, "unexpected trailing content": {append(archive(), archive(file)...), false},
	} {
		t.Run(name, func(t *testing.T) {
			if emptyArchive(bytes.NewReader(tc.b)) != tc.want {
				t.Fatal("incorrect volume classification")
			}
		})
	}
}
