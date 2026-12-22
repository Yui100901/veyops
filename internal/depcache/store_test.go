package depcache

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testBundle(tool string, size int) (Binding, Manifest, []byte) {
	c := Config{Tool: tool, Toolchain: "tool-1.0", MaxMiB: 1, Days: 1}
	data := append([]byte("PK\x03\x04"), bytes.Repeat([]byte("x"), size)...)
	name := "project/a.nupkg"
	c.Lock = "packages.lock.json"
	if tool == "NPM" {
		c.Lock = "package-lock.json"
		copy(data, []byte("\x1f\x8b\x08\x00"))
	}
	sum := sha512.Sum512(data)
	pin := hex.EncodeToString(sum[:])
	switch tool {
	case "MAVEN":
		c.Lock = "deps.sha256"
		sha := sha256.Sum256(data)
		pin = hex.EncodeToString(sha[:])
		name = "org/example/sample.jar"
	case "NPM":
		name = "_cacache/content-v2/sha512/" + pin[:2] + "/" + pin[2:4] + "/" + pin[4:]
	}
	b := Binding{Config: c, Bucket: Bucket("p", "host", "entry", "build"), Trust: strings.Repeat("f", 64), Mode: "USE"}
	m := Manifest{Key: strings.Repeat("a", 64), Pins: []string{pin}}
	return b, m, fmt.Appendf(nil, "%d %s\n%s0 end\n", len(data), name, data)
}

func TestCacheIsolation(t *testing.T) {
	for _, tool := range []string{"NPM", "MAVEN", "NUGET"} {
		t.Run(tool, func(t *testing.T) {
			dir := t.TempDir()
			b, m, body := testBundle(tool, 512)
			now := time.Now().UnixMilli()
			read := func(b Binding, m Manifest, want string) {
				t.Helper()
				f, n, status := b.Restore(dir, m, now)
				if status != want {
					t.Fatal(status, want)
				}
				if f != nil {
					defer f.Close()
					data, err := io.ReadAll(f)
					if err != nil || n != int64(len(body)) || !bytes.Equal(body, data) {
						t.Fatal(err, n)
					}
				}
			}
			read(b, m, "MISS")
			save := func(w io.Writer) error { _, err := w.Write(body); return err }
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					if n, err := b.Save(dir, m, now, save); err != nil || n != int64(len(body)) {
						t.Error(n, err)
					}
				})
			}
			wg.Wait()
			if Usage(dir, b.Bucket, now) != int64(len(body)) {
				t.Fatal("duplicate")
			}
			read(b, m, "HIT")
			for _, bucket := range []string{Bucket("q", "host", "entry", "build"), Bucket("p", "other", "entry", "build"), Bucket("p", "host", "new", "build"), Bucket("p", "host", "entry", "check")} {
				alt := b
				alt.Bucket = bucket
				read(alt, m, "MISS")
			}
			alt := b
			alt.Trust = strings.Repeat("c", 64)
			read(alt, m, "MISS")
			alt = b
			alt.Toolchain = "new"
			read(alt, m, "MISS")
			for _, mode := range []string{"REBUILD", "SKIP"} {
				alt = b
				alt.Mode = mode
				read(alt, m, mode)
			}
			other := m
			other.Key = strings.Repeat("b", 64)
			read(b, other, "MISS")
			path := filepath.Join(dir, Directory)
			files, _ := os.ReadDir(path)
			if len(files) != 1 {
				t.Fatal(files)
			}
			if err := os.WriteFile(filepath.Join(path, files[0].Name()), []byte("damaged"), 0600); err != nil {
				t.Fatal(err)
			}
			read(b, m, "CORRUPT")
			read(b, m, "MISS")
			if _, err := b.Save(dir, m, now, save); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "keep"), []byte("other"), 0600); err != nil {
				t.Fatal(err)
			}
			now += (24 * time.Hour).Milliseconds()
			if err := Sweep(dir, now); err != nil {
				t.Fatal(err)
			}
			read(b, m, "MISS")
			files, _ = os.ReadDir(path)
			if len(files) != 1 || files[0].Name() != "keep" {
				t.Fatal(files)
			}
		})
	}
}

func TestCacheBounds(t *testing.T) {
	dir := t.TempDir()
	b, m, body := testBundle("MAVEN", 600000)
	at := time.Now().UnixMilli()
	save := func(data []byte) error {
		_, err := b.Save(dir, m, at, func(w io.Writer) error { _, err := w.Write(data); return err })
		return err
	}
	for _, raw := range [][]byte{body[:len(body)-1], append(bytes.Clone(body), 1), bytes.ReplaceAll(body, []byte("sample.jar"), []byte("settings.xml")), bytes.ReplaceAll(body, []byte("sample.jar"), []byte("../bad.jar")), bytes.Repeat([]byte("x"), 2<<20)} {
		if save(raw) == nil {
			t.Fatal("untrusted package accepted")
		}
	}
	if err := save(body); err != nil {
		t.Fatal(err)
	}
	m.Key = strings.Repeat("e", 64)
	if err := save(body); err != nil {
		t.Fatal(err)
	}
	if Usage(dir, b.Bucket, at) != int64(len(body)) {
		t.Fatal("not evicted")
	}
	m.Pins = []string{strings.Repeat("a", 64)}
	if save(body) == nil {
		t.Fatal("missing integrity check")
	}
	malicious := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, Directory), filepath.Join(malicious, Directory)); err == nil {
		if _, _, status := b.Restore(malicious, m, at); status != "UNAVAILABLE" {
			t.Fatal(status)
		}
	}
}
