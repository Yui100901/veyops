package control

import (
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/backup"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var backupID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,95}$")

func backupRoot(c backup.Config, create bool) (string, error) {
	if create {
		if e := os.MkdirAll(c.DataDir, 0700); e != nil {
			return "", e
		}
	}
	data, e := filepath.EvalSymlinks(c.DataDir)
	if e != nil {
		return "", e
	}
	root, e := filepath.Abs(filepath.Join(data, "backups"))
	if e != nil {
		return "", e
	}
	web := os.Getenv("WEB_DIST")
	if web == "" {
		web = "apps/web/dist"
	}
	real, e := filepath.EvalSymlinks(web)
	if e == nil {
		web, e = filepath.Abs(real)
		if e != nil {
			return "", e
		}
		rel, e := filepath.Rel(web, root)
		if e != nil {
			return "", e
		}
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return "", reject(503, "备份目录必须位于静态资源目录之外")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	if create {
		if e = os.Mkdir(root, 0700); e != nil && !errors.Is(e, os.ErrExist) {
			return "", e
		}
	}
	stat, e := os.Lstat(root)
	if e != nil {
		return "", e
	}
	if !stat.IsDir() {
		return "", reject(503, "备份目录必须是本地独立目录")
	}
	return root, nil
}
func backupInfo(id string, m backup.Manifest) object {
	return object{"id": id, "createdAt": m.CreatedAt, "databaseClient": m.Database.Client, "fileCount": len(m.Files)}
}
func locateBackup(c backup.Config, id string) (string, error) {
	if !backupID.MatchString(id) {
		return "", reject(404, "找不到备份")
	}
	root, e := backupRoot(c, false)
	if e != nil {
		if errors.Is(e, os.ErrNotExist) {
			return "", reject(404, "找不到备份")
		}
		return "", e
	}
	p := filepath.Join(root, id)
	st, e := os.Lstat(p)
	if errors.Is(e, os.ErrNotExist) || e == nil && !st.IsDir() {
		return "", reject(404, "找不到备份")
	}
	return p, e
}
func (q *request) backupAudit(action, id string, fields object) error {
	_, e := q.write(admin, false, func(q *request) (any, error) { return nil, q.audit(action, "backup", id, fields) })
	return e
}

type download struct {
	file *os.File
	id   string
	size int64
}

func (d *download) send(w http.ResponseWriter) {
	defer os.Remove(d.file.Name())
	defer d.file.Close()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"veyops-backup-%s.tar.gz\"", d.id))
	w.Header().Set("Content-Length", fmt.Sprint(d.size))
	_, _ = io.Copy(w, d.file)
}
func (a *API) backupRoutes(r chi.Router) {
	a.route(r, "GET", "backups", 200, admin, func(q *request) (any, error) {
		c, e := backup.Environment()
		if e != nil {
			return nil, e
		}
		root, e := backupRoot(c, false)
		items := []object{}
		if errors.Is(e, os.ErrNotExist) {
			return items, nil
		}
		if e != nil {
			return nil, e
		}
		entries, e := os.ReadDir(root)
		if e != nil {
			return nil, e
		}
		for _, ent := range entries {
			if ent.IsDir() && backupID.MatchString(ent.Name()) {
				if m, e := backup.Read(filepath.Join(root, ent.Name()), c.Key); e == nil {
					items = append(items, backupInfo(ent.Name(), m))
				}
			}
		}
		sort.Slice(items, func(i, j int) bool {
			l, r := items[i], items[j]
			if l["createdAt"] == r["createdAt"] {
				return field(l, "id") < field(r, "id")
			}
			return field(l, "createdAt") > field(r, "createdAt")
		})
		return items, nil
	})
	a.direct(r, "POST", "backups", 201, admin, func(q *request) (any, error) {
		if !a.creatingBackup.CompareAndSwap(false, true) {
			return nil, reject(409, "正在创建备份，请稍后重试")
		}
		defer a.creatingBackup.Store(false)
		c, e := backup.Environment()
		if e != nil {
			return nil, e
		}
		root, e := backupRoot(c, true)
		if e != nil {
			return nil, e
		}
		id := uuid.NewString()
		p := filepath.Join(root, id)
		m, e := backup.Create(q.Context(), c, p)
		if e != nil {
			return nil, reject(503, "创建备份失败，请检查数据库、客户端和存储")
		}
		e = q.backupAudit("backup.create", id, object{"databaseClient": m.Database.Client, "fileCount": len(m.Files)})
		if e != nil {
			os.RemoveAll(p)
			return nil, e
		}
		return backupInfo(id, m), nil
	})
	a.direct(r, "POST", "backups/{id}/verify", 200, admin, func(q *request) (any, error) {
		c, e := backup.Environment()
		if e != nil {
			return nil, e
		}
		id := chi.URLParam(q.Request, "id")
		p, e := locateBackup(c, id)
		if e != nil {
			return nil, e
		}
		m, e := backup.Verify(q.Context(), p, c.Key)
		if e != nil {
			return nil, reject(409, "备份校验失败，请检查文件完整性和实例主密钥")
		}
		return backupInfo(id, m), q.backupAudit("backup.verify", id, nil)
	})
	a.direct(r, "GET", "backups/{id}/download", 200, admin, func(q *request) (any, error) {
		c, e := backup.Environment()
		if e != nil {
			return nil, e
		}
		id := chi.URLParam(q.Request, "id")
		p, e := locateBackup(c, id)
		if e != nil {
			return nil, e
		}
		tmp, e := os.CreateTemp(filepath.Dir(p), ".veyops-download-")
		if e != nil {
			return nil, e
		}
		handedOff := false
		defer func() {
			if !handedOff {
				tmp.Close()
				os.Remove(tmp.Name())
			}
		}()
		if e = backup.Archive(q.Context(), p, c.Key, tmp); e != nil {
			return nil, reject(409, "备份校验或归档失败")
		}
		size, e := tmp.Seek(0, io.SeekCurrent)
		if e != nil {
			return nil, e
		}
		if _, e = tmp.Seek(0, io.SeekStart); e != nil {
			return nil, e
		}
		if e = q.backupAudit("backup.download", id, nil); e != nil {
			return nil, e
		}
		handedOff = true
		return &download{tmp, id, size}, nil
	})
}
