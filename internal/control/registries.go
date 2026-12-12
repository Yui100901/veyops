package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) registryRoutes(r chi.Router) {
	a.route(r, "GET", "registries", 200, signed, func(q *request) (any, error) {
		list, e := q.rows("select * from registries order by created_at desc,id")
		for i, row := range list {
			list[i] = registryView(row)
		}
		return list, e
	})
	a.direct(r, "POST", "images/registries/{id}/archive", 200, operator, (*request).exportRegistryArchive)
	a.direct(r, "POST", "registries/{id}/test", 200, admin, testRegistry)
	a.route(r, "POST", "registries", 201, admin, saveRegistry)
	a.route(r, "PATCH", "registries/{id}", 200, admin, saveRegistry)
	a.route(r, "DELETE", "registries/{id}", 200, admin, deleteRegistry)
	a.direct(r, "GET", "images/registries/{id}", 200, signed, func(q *request) (any, error) { return q.browseRegistry(false) })
	a.direct(r, "GET", "images/registries/{id}/tags", 200, signed, func(q *request) (any, error) { return q.browseRegistry(true) })
}

func registryView(r object) object {
	return object{"id": r["id"], "name": r["name"], "registryUrl": r["registry_url"], "credentialId": r["credential_id"], "createdAt": r["created_at"]}
}
func (q *request) registryRow(id string, lock bool) (object, error) {
	if lock {
		if _, e := q.exec("update registries set name=name where id=?", id); e != nil {
			return nil, e
		}
	}
	rs, e := q.rows("select * from registries where id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rs) == 0 {
		return nil, reject(404, "镜像仓库不存在")
	}
	return rs[0], nil
}
func saveRegistry(q *request) (any, error) {
	b, e := q.body("name", "registryUrl", "credentialId")
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	id := chi.URLParam(q.Request, "id")
	create := id == ""
	row := object{}
	if !create {
		row, e = q.registryRow(id, true)
		if e != nil {
			return nil, e
		}
	}
	name := field(row, "name")
	addr := field(row, "registry_url")
	cred := row["credential_id"]
	if _, ok := b["name"]; create || ok {
		name = strings.TrimSpace(field(b, "name"))
		if !validText(name, 1, 120) {
			return nil, reject(400, "请输入镜像仓库名称")
		}
	}
	if _, ok := b["registryUrl"]; create || ok {
		addr, e = registryapi.Address(field(b, "registryUrl"))
		if e != nil {
			return nil, reject(400, "请输入有效的 Registry 主机名和可选端口")
		}
	}
	if v, ok := b["credentialId"]; ok {
		cred = v
		if v != nil {
			s, ok := v.(string)
			if _, e := uuid.Parse(s); !ok || e != nil {
				return nil, reject(400, "Registry 凭据无效")
			}
			var exists bool
			// Use the same credential row lock as rotation so an inactive credential cannot be newly bound.
			e = q.row("update credentials set status=status where id=? and status='ACTIVE' and type in ('DOCKER_REGISTRY','USERNAME_PASSWORD') returning true", s).Scan(&exists)
			if errors.Is(e, sql.ErrNoRows) {
				return nil, reject(400, "请选择启用的 Registry 用户名密码凭据")
			}
			if e != nil {
				return nil, e
			}
		}
	} else if !create && addr != row["registry_url"] && cred != nil {
		return nil, reject(400, "变更地址时请重新选择凭据或改为匿名访问")
	}
	action := "registry.update"
	if create {
		action = "registry.create"
		id = uuid.NewString()
		_, e = q.exec("insert into registries(id,name,registry_url,credential_id,created_at) values(?,?,?,?,?)", id, name, addr, cred, now())
	} else {
		changed := 0
		if addr != row["registry_url"] || cred != row["credential_id"] {
			changed = 1
		}
		_, e = q.exec("update registries set name=?,registry_url=?,credential_id=?,cache_revision=cache_revision+? where id=?", name, addr, cred, changed, id)
		if e == nil && changed == 1 {
			_, e = q.exec("delete from registry_repositories where registry_id=?", id)
		}
	}
	if e != nil {
		return nil, e
	}
	r, e := q.registryRow(id, false)
	if e != nil {
		return nil, e
	}
	return registryView(r), q.audit(action, "registry", id, nil)
}
func deleteRegistry(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	if _, e := q.registryRow(id, true); e != nil {
		return nil, e
	}
	refs, e := q.targetReferences("REGISTRY", id, true)
	if e != nil {
		return nil, e
	}
	if len(refs) > 0 {
		return nil, &problem{status: 409, message: "镜像仓库仍被项目引用", references: refs}
	}
	blocked := reject(409, "镜像仓库被流水线版本或镜像产物引用")
	var exists bool
	if e = q.row("select exists(select 1 from artifacts where registry_id=?)", id).Scan(&exists); e != nil {
		return nil, e
	}
	if exists {
		return nil, blocked
	}
	rs, e := q.rows("select definition_json from pipeline_versions where definition_json like ?", "%"+id+"%")
	if e != nil {
		return nil, e
	}
	for _, r := range rs {
		var p object
		if e = json.Unmarshal([]byte(field(r, "definition_json")), &p); e != nil {
			return nil, e
		}
		if p["registryId"] == id {
			return nil, blocked
		}
	}
	if _, e = q.exec("delete from registries where id=?", id); e != nil {
		if foreignKeyConflict(e) {
			return nil, blocked
		}
		return nil, e
	}
	return success(), q.audit("registry.delete", "registry", id, nil)
}

func (q *request) registryLogin(row object) (string, string, error) {
	binding, err := q.registryBinding(row)
	if err != nil {
		return "", "", err
	}
	return q.openRegistryBinding(binding)
}

// The revision and encrypted secret must come from the same row. A second
// nonce lookup could associate a rotated revision with the previous password.
func (q *request) registryBinding(row object) (usageBinding, error) {
	cred := field(row, "credential_id")
	if cred == "" {
		return usageBinding{}, nil
	}
	binding, err := q.checkBinding(cred, "registry", field(row, "id"))
	if err != nil {
		return usageBinding{}, err
	}
	b := binding.row
	if b["registry_url"] != row["registry_url"] || (b["type"] != "DOCKER_REGISTRY" && b["type"] != "USERNAME_PASSWORD") || field(b, "nonce") == "" {
		return usageBinding{}, reject(409, "Registry 连接已变化")
	}
	return binding, nil
}

func (q *request) openRegistryBinding(binding usageBinding) (string, string, error) {
	b := binding.row
	if b == nil {
		return "", "", nil
	}
	if q.api.Vault == nil {
		return "", "", reject(409, "Registry 连接已变化")
	}
	v, e := q.api.Vault.Open(secrets.Envelope{Ciphertext: field(b, "ciphertext"), Nonce: field(b, "nonce"), Tag: field(b, "auth_tag")})
	if e != nil || v["username"] == "" || v["password"] == "" {
		return "", "", reject(400, "无法读取 Registry 凭据")
	}
	return v["username"], v["password"], nil
}

func testRegistry(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	row, e := q.registryRow(id, false)
	if e != nil {
		return nil, e
	}
	user, pass, e := q.registryLogin(row)
	if e != nil {
		return nil, e
	}
	ok, auth := registryapi.Verify(q.Context(), field(row, "registry_url"), user, pass, q.api.RegistryTransport)
	msg := "无法验证 Registry V2，请检查地址、凭据和证书"
	if ok {
		msg = "匿名连接成功"
		if auth {
			msg = "连接与认证成功"
		} else if user != "" {
			msg = "连接成功，仓库允许匿名访问，本次未验证凭据"
		}
	}
	return q.write(admin, false, func(q *request) (any, error) {
		current, e := q.registryRow(id, true)
		if e != nil {
			return nil, e
		}
		if current["cache_revision"] != row["cache_revision"] {
			return nil, reject(409, "Registry 连接已变更，请重新验证")
		}
		return object{"success": ok, "authenticated": auth, "message": msg}, q.audit("registry.test", "registry", id, object{"success": ok, "authenticated": auth})
	})
}
