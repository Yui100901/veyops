package backup

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/secrets"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func Environment() (Config, error) {
	key, e := secrets.Key()
	c := Config{Key: key, DataDir: os.Getenv("DATA_DIR"), Client: os.Getenv("DATABASE_CLIENT"), Location: os.Getenv("DATABASE_PATH")}
	if e != nil {
		return c, e
	}
	if c.DataDir == "" {
		c.DataDir = "data"
	}
	if c.Client == "" {
		c.Client = "sqlite"
	}
	switch c.Client {
	case "sqlite":
		if c.Location == "" {
			c.Location = "data/database/app.db"
		}
		if c.Location == ":memory:" {
			return c, errors.New("backup requires a persistent database")
		}
	case "postgres":
		c.Location = os.Getenv("DATABASE_URL")
		if c.Location == "" {
			return c, errors.New("DATABASE_URL required")
		}
	default:
		return c, errors.New("unsupported database")
	}
	return c, nil
}
func canonical(p string) (string, error) {
	p, e := filepath.Abs(p)
	if e != nil {
		return "", e
	}
	real, e := filepath.EvalSymlinks(p)
	if e == nil {
		return real, nil
	}
	if !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	if _, le := os.Lstat(p); le == nil {
		return "", errors.New("dangling symlink")
	}
	parent, e := canonical(filepath.Dir(p))
	return filepath.Join(parent, filepath.Base(p)), e
}
func inside(parent, path string) bool {
	rel, e := filepath.Rel(parent, path)
	return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}
func Create(ctx context.Context, c Config, destination string) (Manifest, error) {
	var m Manifest
	root, e := canonical(c.DataDir)
	if e != nil {
		return m, e
	}
	out, e := canonical(destination)
	if e != nil {
		return m, e
	}
	if inside(filepath.Join(root, installationFile), out) {
		return m, errors.New("backup overlaps modules.json")
	}
	if inside(out, root) {
		return m, errors.New("backup cannot contain the data directory")
	}
	for _, dir := range managed {
		if inside(filepath.Join(root, dir), out) {
			return m, errors.New("backup overlaps managed files")
		}
	}
	if e = os.MkdirAll(filepath.Dir(out), 0700); e != nil {
		return m, e
	}
	if _, e = os.Lstat(out); !errors.Is(e, os.ErrNotExist) {
		return m, errors.New("backup destination already exists or cannot be checked")
	}
	stage, e := os.MkdirTemp(filepath.Dir(out), ".veyops-backup-")
	if e != nil {
		return m, e
	}
	defer os.RemoveAll(stage)
	dst, e := os.OpenRoot(stage)
	if e != nil {
		return m, e
	}
	defer dst.Close()
	db := dbFile(c.Client)
	var apps []appEntry
	m.Database, apps, e = snapshot(ctx, c, filepath.Join(stage, db))
	if e != nil {
		return m, e
	}
	if e = dst.Chmod(db, 0600); e != nil {
		return m, e
	}
	sum, e := copyData(ctx, dst, db, io.Discard)
	if e != nil {
		return m, e
	}
	m.Files = []File{{db, sum}}
	src, e := os.OpenRoot(root)
	if e != nil {
		return m, e
	}
	defer src.Close()
	if info, err := src.Lstat(installationFile); err == nil {
		if !info.Mode().IsRegular() {
			return m, errors.New("modules.json must be a regular file")
		}
		sum, err := copyInto(ctx, src, installationFile, dst)
		if err != nil {
			return m, err
		}
		m.Files = append(m.Files, File{installationFile, sum})
	} else if !errors.Is(err, os.ErrNotExist) {
		return m, err
	}
	for _, app := range apps {
		sum, err := copyInto(ctx, src, app.path, dst)
		if err != nil {
			return m, err
		}
		if err = app.check(dst, c.Key); err != nil {
			return m, err
		}
		m.Files = append(m.Files, File{app.path, sum})
	}
	for _, d := range managed {
		if d == appDirectory {
			// Never walk this directory. It also holds decrypted work trees.
			continue
		}
		if _, e = src.Lstat(d); errors.Is(e, os.ErrNotExist) {
			continue
		} else if e != nil {
			return m, e
		}
		e = fs.WalkDir(src.FS(), d, func(path string, entry fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if strings.EqualFold(path, "config/encryption.key") || strings.HasPrefix(path, "artifacts/") && strings.Count(path, "/") == 1 && strings.HasSuffix(path, ".partial") {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			if !entry.Type().IsRegular() || !allowed(path) {
				return invalid
			}
			sum, e := copyInto(ctx, src, path, dst)
			if e == nil {
				m.Files = append(m.Files, File{path, sum})
			}
			return e
		})
		if e != nil {
			return m, e
		}
	}
	m.Version = 1
	m.CreatedAt = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if e = enc.Encode(m); e != nil {
		return m, e
	}
	data := bytes.TrimSpace(raw.Bytes())
	sig := hex.EncodeToString(sign(c.Key, data))
	body := append([]byte(`{"manifest":`), data...)
	body = append(body, []byte(`,"hmac":"`+sig+`"}`)...)
	if e = os.WriteFile(filepath.Join(stage, "manifest.json"), body, 0600); e != nil {
		return m, e
	}
	// Reserve destination exclusively. A consumer only sees a manifest after publication.
	if e = os.Mkdir(out, 0700); e != nil {
		return m, e
	}
	published := false
	defer func() {
		if !published {
			os.RemoveAll(out)
		}
	}()
	entries, e := os.ReadDir(stage)
	if e != nil {
		return m, e
	}
	for _, entry := range entries {
		if entry.Name() != "manifest.json" {
			if e = os.Rename(filepath.Join(stage, entry.Name()), filepath.Join(out, entry.Name())); e != nil {
				return m, e
			}
		}
	}
	if e = os.Rename(filepath.Join(stage, "manifest.json"), filepath.Join(out, "manifest.json")); e != nil {
		return m, e
	}
	published = true
	return m, nil
}
func emptyManaged(root *os.Root) error {
	for _, d := range managed {
		info, e := root.Lstat(d)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil || !info.IsDir() {
			return fmt.Errorf("restore requires empty %s", d)
		}
		entries, e := fs.ReadDir(root.FS(), d)
		if e != nil {
			return e
		}
		for _, entry := range entries {
			if d != "config" || entry.Name() != "encryption.key" || !entry.Type().IsRegular() {
				return fmt.Errorf("restore requires empty %s", d)
			}
		}
	}
	return nil
}
func Restore(ctx context.Context, c Config, source string) (Manifest, error) {
	var m Manifest
	from, e := filepath.EvalSymlinks(source)
	if e != nil {
		return m, e
	}
	from, e = filepath.Abs(from)
	if e != nil {
		return m, e
	}
	root, e := canonical(c.DataDir)
	if e != nil {
		return m, e
	}
	if inside(from, root) {
		return m, errors.New("restore target overlaps the backup")
	}
	src, e := os.OpenRoot(from)
	if e != nil {
		return m, e
	}
	defer src.Close()
	m, _, e = readManifest(src, c.Key)
	if e != nil {
		return m, e
	}
	if c.Client != m.Database.Client {
		return m, errors.New("restore database type differs")
	}
	if c.Client == "sqlite" {
		c.Location, e = canonical(c.Location)
		if e != nil || inside(from, c.Location) {
			return m, errors.New("unsafe SQLite restore target")
		}
		for _, s := range []string{"", "-wal", "-journal", "-shm"} {
			if _, e = os.Lstat(c.Location + s); !errors.Is(e, os.ErrNotExist) {
				return m, errors.New("SQLite destination is occupied")
			}
		}
	} else {
		name, used, _, e := schemaInfo(ctx, c.Location)
		if e != nil {
			return m, e
		}
		if name != m.Database.Schema || used {
			return m, errors.New("destination schema must be empty and match the backup")
		}
	}
	if e = os.MkdirAll(root, 0700); e != nil {
		return m, e
	}
	dst, e := os.OpenRoot(root)
	if e != nil {
		return m, e
	}
	defer dst.Close()
	stage := filepath.Join(root, ".veyops-restore")
	if e = os.Mkdir(stage, 0700); e != nil {
		return m, errors.New("restore already running or interrupted; inspect .veyops-restore")
	}
	defer os.RemoveAll(stage)
	pending, e := os.OpenRoot(stage)
	if e != nil {
		return m, e
	}
	defer pending.Close()
	if e = emptyManaged(dst); e != nil {
		return m, e
	}
	for _, entry := range m.Files {
		if entry.Path == installationFile {
			if _, err := dst.Lstat(installationFile); !errors.Is(err, os.ErrNotExist) {
				return m, errors.New("restore requires an unused modules.json path")
			}
		}
		sum, e := copyInto(ctx, src, entry.Path, pending)
		if e != nil {
			return m, e
		}
		if sum != entry.SHA {
			return m, fmt.Errorf("checksum mismatch: %s", entry.Path)
		}
	}
	db := dbFile(c.Client)
	if c.Client == "sqlite" {
		if e = sqliteCheck(ctx, filepath.Join(stage, db)); e != nil {
			return m, e
		}
	}
	var installed, createdDirs []string
	keep := false
	defer func() {
		if !keep {
			for _, f := range installed {
				dst.Remove(f)
			}
			for i := len(createdDirs) - 1; i >= 0; i-- {
				dst.Remove(createdDirs[i])
			}
		}
	}()
	for _, f := range m.Files {
		if f.Path == db {
			continue
		}
		dir := ""
		for _, part := range strings.Split(filepath.Dir(f.Path), string(filepath.Separator)) {
			if part == "." {
				continue
			}
			dir = filepath.Join(dir, part)
			if e = dst.Mkdir(dir, 0700); e == nil {
				createdDirs = append(createdDirs, dir)
			} else if !errors.Is(e, os.ErrExist) {
				return m, e
			} else if info, err := dst.Lstat(dir); err != nil || !info.IsDir() {
				return m, errors.New("unsafe destination directory")
			}
		}
		if e = dst.Link(".veyops-restore/"+f.Path, f.Path); e != nil {
			return m, e
		}
		installed = append(installed, f.Path)
	}
	if c.Client == "sqlite" {
		if e = os.MkdirAll(filepath.Dir(c.Location), 0700); e != nil {
			return m, e
		}
		tmp, e := os.CreateTemp(filepath.Dir(c.Location), ".veyops-sqlite-")
		if e != nil {
			return m, e
		}
		defer os.Remove(tmp.Name())
		sum, e := copyData(ctx, pending, db, tmp)
		ce := tmp.Close()
		if e != nil || ce != nil {
			return m, errors.Join(e, ce)
		}
		for _, f := range m.Files {
			if f.Path == db && sum != f.SHA {
				return m, invalid
			}
		}
		if e = os.Link(tmp.Name(), c.Location); e != nil {
			return m, e
		}
	} else if e = restorePG(ctx, c, m, stage); e != nil {
		inspect, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, used, _, check := schemaInfo(inspect, c.Location)
		if used || check != nil {
			keep = true
			return m, errors.New("PostgreSQL restore outcome uncertain; files retained for inspection")
		}
		return m, e
	}
	keep = true
	return m, nil
}
