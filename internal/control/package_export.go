package control

import (
	"bytes"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

type packageTicket struct {
	packageID, actor string
	key              []byte
	expires          int64
}
type packageTickets struct {
	mu     sync.Mutex
	active map[string]packageTicket
}

func (t *packageTickets) issue(id, user string, key []byte) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	stamp := now()
	for token, v := range t.active {
		if v.expires <= stamp {
			clear(v.key)
			delete(t.active, token)
		}
	}
	if len(t.active) >= 128 {
		return "", reject(409, "下载请求过多")
	}
	if t.active == nil {
		t.active = map[string]packageTicket{}
	}
	token := uuid.NewString()
	t.active[token] = packageTicket{id, user, key, stamp + time.Minute.Milliseconds()}
	return token, nil
}
func (t *packageTickets) consume(id, user, token string) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.active[token]
	if ok && v.expires <= now() {
		clear(v.key)
		delete(t.active, token)
		ok = false
	}
	if !ok || v.packageID != id || v.actor != user {
		return nil, reject(404, "下载链接已过期")
	}
	delete(t.active, token)
	return v.key, nil
}

func (q *request) packageTicket() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	b, err := q.body("key")
	if err != nil {
		return nil, err
	}
	if !planHash.MatchString(field(b, "key")) {
		return nil, reject(400, "请输入备份包的 64 位十六进制恢复密钥")
	}
	var found bool
	err = q.row("select exists(select 1 from docker_app_packages where id=?)", id).Scan(&found)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, reject(404, "应用备份包不存在")
	}
	key, err := hex.DecodeString(field(b, "key"))
	if err != nil {
		return nil, err
	}
	ticket, err := q.api.packageTickets.issue(id, q.user.ID, key)
	return object{"ticket": ticket}, err
}

type packageDownload struct {
	file   *os.File
	id     string
	header []byte
	size   int64
}

func (d *packageDownload) send(w http.ResponseWriter) {
	defer d.file.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+d.id+`.veyapp"`)
	w.Header().Set("Content-Length", strconv.FormatInt(d.size, 10))
	_, _ = io.Copy(w, io.MultiReader(bytes.NewReader(d.header), io.LimitReader(d.file, d.size-int64(len(d.header)))))
}
func (q *request) redeemPackage() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	token, err := resourceParam(q, "ticket")
	if err != nil {
		return nil, err
	}
	key, err := q.api.packageTickets.consume(id, q.user.ID, token)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	if q.api.Vault == nil {
		return nil, reject(503, "凭据加密服务不可用")
	}
	root, err := os.OpenRoot(filepath.Join(taskLogDir(), "app-transfers"))
	if err != nil {
		return nil, reject(409, "备份包文件不可用")
	}
	defer root.Close()
	name := id + ".veyapp"
	meta, err := root.Lstat(name)
	if err != nil || !meta.Mode().IsRegular() {
		return nil, reject(409, "备份包文件不是普通文件")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, reject(409, "备份包文件无法读取")
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil || !os.SameFile(meta, info) || info.Size() <= secrets.PackageHeaderSize+16 || info.Size() > packageLimit+4096 {
		return nil, reject(409, "备份包长度或身份无效")
	}
	var header [secrets.PackageHeaderSize]byte
	if _, err = io.ReadFull(f, header[:]); err != nil {
		return nil, reject(409, "备份包头读取失败")
	}
	wrapped, err := q.api.Vault.RewrapPackageHeader(header[:], key)
	if err != nil {
		return nil, reject(409, err.Error())
	}
	_, err = q.write(admin, false, func(q *request) (any, error) {
		var entry string
		err := q.row("select id from docker_app_packages where id=?", id).Scan(&entry)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(404, "应用备份包不存在")
		}
		if err != nil {
			return nil, err
		}
		return nil, q.audit("app-transfer.package.export", "app-package", id, object{})
	})
	if err != nil {
		return nil, err
	}
	ok = true
	return &packageDownload{f, id, wrapped, info.Size()}, nil
}
