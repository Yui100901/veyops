package workspace

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestDirectoryMatchesPersistedManifest(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "dist"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"dist/index": "hello", "dist.log": "a", ".env.prod": "secret", "vars": "ignore"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Directory(t.Context(), dir, true, []string{"vars"})
	if err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("veyops-directory-v1\x00D\x00./dist\x00F\x00./dist.log\x00%x\x001\x00F\x00./dist/index\x00%x\x005\x00", sha256.Sum256([]byte("a")), sha256.Sum256([]byte("hello")))
	if got.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(manifest))) || got.SizeBytes != 6 {
		t.Fatal(got)
	}
}
