package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/archivefile"
	"github.com/Yui100901/veyops/internal/modules"
)

type File struct {
	Path string `json:"path"`
	SHA  string `json:"sha256"`
}
type Database struct {
	Client string `json:"client"`
	Schema string `json:"schema,omitempty"`
}
type Manifest struct {
	Version   int      `json:"version"`
	CreatedAt string   `json:"createdAt"`
	Database  Database `json:"database"`
	Files     []File   `json:"files"`
}
type Config struct {
	DataDir, Client, Location string
	Key                       []byte
}

const installationFile = modules.InstallationFile

var managed = []string{"artifacts", "logs", "config", appDirectory}
var invalid = errors.New("invalid or unauthenticated backup")

func dbFile(client string) string {
	if client == "postgres" {
		return "database.dump"
	}
	return "database.sqlite"
}
func allowed(s string) bool {
	if s == installationFile {
		return true
	}
	if !fs.ValidPath(s) || strings.ContainsAny(s, "\\:\x00") || strings.EqualFold(s, "config/encryption.key") {
		return false
	}
	if strings.HasPrefix(s, appDirectory+"/") {
		return validAppPath(s)
	}
	for _, d := range managed {
		if strings.HasPrefix(s, d+"/") {
			return true
		}
	}
	return false
}
func sign(key, raw []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("veyops-backup-v1\x00"))
	h.Write(raw)
	return h.Sum(nil)
}
func checkedFile(root *os.Root, name string) (*os.File, error) {
	parts := strings.Split(name, "/")
	for i := range parts[:len(parts)-1] {
		info, e := root.Lstat(strings.Join(parts[:i+1], "/"))
		if e != nil {
			return nil, e
		}
		if !info.IsDir() {
			return nil, invalid
		}
	}
	return archivefile.Open(root, name)
}
func readManifest(root *os.Root, key []byte) (Manifest, []byte, error) {
	var m Manifest
	f, e := checkedFile(root, "manifest.json")
	if e != nil {
		return m, nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, (16<<20)+1))
	if e != nil || len(b) > 16<<20 {
		return m, nil, invalid
	}
	var envelope struct {
		Manifest json.RawMessage
		Hmac     string
	}
	if json.Unmarshal(b, &envelope) != nil {
		return m, nil, invalid
	}
	var raw bytes.Buffer
	if json.Compact(&raw, envelope.Manifest) != nil {
		return m, nil, invalid
	}
	sig, e := hex.DecodeString(envelope.Hmac)
	if e != nil || !hmac.Equal(sig, sign(key, raw.Bytes())) {
		return m, nil, invalid
	}
	if json.Unmarshal(raw.Bytes(), &m) != nil || m.Version != 1 || m.Database.Client != "sqlite" && m.Database.Client != "postgres" || m.Database.Client == "postgres" && m.Database.Schema == "" {
		return m, nil, invalid
	}
	if _, e = time.Parse(time.RFC3339Nano, m.CreatedAt); e != nil {
		return m, nil, invalid
	}
	seen := map[string]bool{}
	db := dbFile(m.Database.Client)
	for _, file := range m.Files {
		hash, e := hex.DecodeString(file.SHA)
		if e != nil || len(hash) != 32 || seen[file.Path] || (file.Path != db && !allowed(file.Path)) {
			return m, nil, invalid
		}
		seen[file.Path] = true
	}
	if !seen[db] {
		return m, nil, invalid
	}
	return m, b, nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if e := c.ctx.Err(); e != nil {
		return 0, e
	}
	return c.r.Read(p)
}
func copyData(ctx context.Context, root *os.Root, path string, out io.Writer) (string, error) {
	f, e := checkedFile(root, path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	src, dst := ctxReader{ctx, f}, io.MultiWriter(out, h)
	if path == installationFile {
		// Read only the default manifest under the pinned data root. Never
		// follow a configured external path or walk the data root for files.
		spec, err := modules.ReadInstallation(io.TeeReader(src, dst))
		if err == nil {
			_, err = spec.Resolve()
		}
		if err != nil {
			return "", errors.New("invalid modules.json in backup, check installation settings")
		}
	} else {
		_, e = io.Copy(dst, src)
	}
	return hex.EncodeToString(h.Sum(nil)), e
}
func copyInto(ctx context.Context, root *os.Root, file string, to *os.Root) (string, error) {
	if e := to.MkdirAll(filepath.Dir(file), 0700); e != nil {
		return "", e
	}
	f, e := to.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return "", e
	}
	sum, e := copyData(ctx, root, file, f)
	closeErr := f.Close()
	return sum, errors.Join(e, closeErr)
}
func Verify(ctx context.Context, dir string, key []byte) (Manifest, error) {
	r, e := os.OpenRoot(dir)
	if e != nil {
		return Manifest{}, e
	}
	defer r.Close()
	m, _, e := readManifest(r, key)
	if e != nil {
		return m, e
	}
	for _, entry := range m.Files {
		sum, e := copyData(ctx, r, entry.Path, io.Discard)
		if e != nil {
			return m, e
		}
		if sum != entry.SHA {
			return m, fmt.Errorf("checksum mismatch: %s", entry.Path)
		}
	}
	return m, nil
}
func Read(dir string, key []byte) (Manifest, error) {
	r, e := os.OpenRoot(dir)
	if e != nil {
		return Manifest{}, e
	}
	defer r.Close()
	m, _, e := readManifest(r, key)
	return m, e
}

// Archive checks the bytes it writes, so a changed file never becomes a valid download.
// The caller publishes the temporary archive only after this function succeeds.
func Archive(ctx context.Context, dir string, key []byte, out io.Writer) error {
	r, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer r.Close()
	m, raw, e := readManifest(r, key)
	if e != nil {
		return e
	}
	z := gzip.NewWriter(out)
	t := tar.NewWriter(z)
	if e = t.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0600, Size: int64(len(raw))}); e != nil {
		return e
	}
	if _, e = t.Write(raw); e != nil {
		return e
	}
	for _, entry := range m.Files {
		f, e := checkedFile(r, entry.Path)
		if e != nil {
			return e
		}
		info, e := f.Stat()
		if e == nil {
			e = t.WriteHeader(&tar.Header{Name: entry.Path, Mode: 0600, Size: info.Size()})
		}
		h := sha256.New()
		if e == nil {
			_, e = io.Copy(io.MultiWriter(t, h), ctxReader{ctx, f})
		}
		f.Close()
		if e != nil {
			return e
		}
		if hex.EncodeToString(h.Sum(nil)) != entry.SHA {
			return invalid
		}
	}
	if e = t.Close(); e != nil {
		return e
	}
	return z.Close()
}
