package control

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

const appImportPath = "app-transfers/packages/import"
const dmImportPath = "app-transfers/packages/media-import"

func (q *request) importApp() (any, error) {
	content := q.Header.Get("Content-Type")
	media, _, err := mime.ParseMediaType(content)
	encoding := q.Header.Get("Content-Encoding")
	if err != nil || encoding != "" && encoding != "identity" {
		return nil, reject(400, "应用包上传编码无效")
	}
	dm := q.URL.Path == prefix+dmImportPath
	if dm && media != "multipart/form-data" || !dm && (media != "application/octet-stream" || !planHash.MatchString(q.Header.Get("X-Veyops-Recovery-Key"))) {
		return nil, reject(400, "请核对应用包格式及恢复密钥")
	}
	if q.api.Vault == nil {
		return nil, reject(503, "平台凭据密钥不可用")
	}
	select {
	case q.api.archiveSlots <- struct{}{}:
		defer func() { <-q.api.archiveSlots }()
	default:
		return nil, reject(429, "其他归档正在校验")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 30*time.Minute)
	defer cancel()
	dir, err := appWorkDir()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	id := uuid.NewString()
	name := "离线导入 " + id[:8]
	var manifest object
	var state, sealed string
	if dm {
		if err = ImportMedia(ctx, dir, content, appReader{ctx, q.Body}); err == nil {
			manifest, err = appDMManifest(dir)
		}
		if err == nil {
			name = "dm v1 · " + field(obj(items(manifest["containers"])[0]), "name")
			manifest, state, sealed, err = q.sealApp(ctx, dir, manifest)
		}
	} else {
		key, _ := hex.DecodeString(q.Header.Get("X-Veyops-Recovery-Key"))
		defer clear(key)
		recovery, e := secrets.New(key)
		if e != nil {
			return nil, reject(400, "恢复密钥无效")
		}
		manifest, state, sealed, err = readAppPackage(ctx, q.Body, dir, recovery, q.api.Vault)
	}
	if err != nil {
		var limit *http.MaxBytesError
		switch {
		case errors.As(err, &limit):
			return nil, reject(413, "上传的应用包过大")
		case errors.Is(err, errMediaSpace), errors.Is(err, syscall.ENOSPC):
			return nil, reject(507, "应用包处理空间不足")
		default:
			return nil, reject(409, "请核对应用包的完整性、签名、恢复密钥及资源配置")
		}
	}
	return q.registerApp(id, name, manifest, state, sealed, nil)
}

func appDMManifest(dir string) (object, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "dm-input.json"))
	if err != nil {
		return nil, err
	}
	var data object
	if json.Unmarshal(raw, &data) != nil {
		return nil, errAppPackage
	}
	var ids []string
	var containers []any
	networks, volumes := []any{}, []any{}
	nets := obj(data["networks"])
	vols := obj(data["volumes"])
	seen, named := map[string]bool{}, map[string]bool{}
	for _, entry := range items(data["containers"]) {
		c, err := appProjectContainer(obj(entry))
		if err != nil {
			return nil, err
		}
		ids = append(ids, field(c, "id"))
		containers = append(containers, c)
		for _, v := range items(c["mounts"]) {
			m := obj(v)
			if m["kind"] == "named" {
				named[field(m, "source")] = true
			}
		}
		for _, v := range items(c["networks"]) {
			name := field(obj(v), "name")
			if seen[name] {
				continue
			}
			seen[name] = true
			n := obj(nets[name])
			if n == nil {
				n = object{"internal": false}
				switch name {
				case "none":
					n["driver"] = "null"
				case "bridge":
					n["driver"] = "bridge"
				default:
					return nil, errAppPackage
				}
			}
			n["name"] = name
			networks = append(networks, n)
		}
	}
	if len(ids) == 0 {
		return nil, errAppPackage
	}
	var names []string
	for name := range vols {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		volumes = append(volumes, object{"name": name, "driver": vols[name], "copyable": named[name], "writers": []string{}})
	}
	return object{"version": 1, "engine": "dm-v1:" + selectionHash(ids), "created": now(), "containers": containers, "networks": networks, "volumes": volumes, "images": data["images"]}, nil
}

func (q *request) registerApp(id, name string, m object, state, sealed string, worker object) (any, error) {
	if uuid.Validate(id) != nil {
		return nil, errAppPackage
	}
	info, err := os.Lstat(sealed)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errAppPackage
	}
	dest := filepath.Join(taskLogDir(), "app-transfers", id+".veyapp")
	linked := false
	ret, err := q.jobTransaction(func() (any, error) {
		if worker != nil {
			if err := q.appLease(worker); err != nil {
				return nil, err
			}
		} else if err := q.authorize(admin, true); err != nil {
			return nil, err
		}
		if err := os.Link(sealed, dest); err != nil {
			return nil, err
		}
		linked = true
		_, err := q.exec("insert into docker_app_packages(id,name,actor_id,bytes,signature,created_at,summary_json) values(?,?,?,?,?,?,?)", id, name, q.user.ID, info.Size(), state, now(), encode(appSummary(m)))
		if err != nil {
			return nil, err
		}
		if err = q.audit("app-transfer.package.register", "app-package", id, object{"bytes": info.Size()}); err != nil {
			return nil, err
		}
		return object{"id": id, "name": name, "bytes": info.Size(), "signature": state}, nil
	})
	if err != nil && linked {
		// A lost commit response must never cause a durable package to disappear.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(q.Context()), 5*time.Second)
		defer cancel()
		var exists bool
		if e := q.api.recoveryRequest(ctx).row("select exists(select 1 from docker_app_packages where id=?)", id).Scan(&exists); e == nil && !exists {
			if current, e := os.Lstat(dest); e == nil && os.SameFile(current, info) {
				_ = os.Remove(dest)
			}
		}
	}
	return ret, err
}
