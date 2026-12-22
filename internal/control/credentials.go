package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"regexp"
	"slices"
)

const credFields = `id,name,type,status,created_at as "createdAt",updated_at as "updatedAt"`

var secretMeta = regexp.MustCompile(`(?i)password|secret|token|key`)
var types = []string{"SSH_PASSWORD", "SSH_KEY", gitssh.Kind, "GIT_TOKEN", "GIT_PASSWORD", "API_KEY", "API_SECRET", "DOCKER_REGISTRY", "USERNAME_PASSWORD", "CUSTOM_SECRET"}

func (a *API) credentialRoutes(r chi.Router) {
	a.direct(r, "POST", "credentials/{id}/usage/check", 201, admin, a.verifyUsage)
	a.route(r, "GET", "credentials", 200, signed, func(q *request) (any, error) {
		return q.rows("select " + credFields + " from credentials where type<>'ENVIRONMENT_VARIABLE' order by created_at desc")
	})
	a.route(r, "POST", "credentials", 201, admin, a.saveCredential)
	a.route(r, "PATCH", "credentials/{id}", 200, admin, guardNodeChange("credential", false, a.saveCredential))
}
func (q *request) graphLock() error { return q.lock("projects:dependency-graph-lock") }
func (a *API) saveCredential(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	keys := []string{"name", "type", "secret", "metadata"}
	edit := id != ""
	if edit {
		keys = []string{"name", "secret", "status"}
	}
	o, e := q.body(keys...)
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	name := field(o, "name")
	kind := field(o, "type")
	status := "ACTIVE"
	reactivated := false
	if edit {
		var previous string
		e = q.row("select type,name,status from credentials where id=? and type<>'ENVIRONMENT_VARIABLE'", id).Scan(&kind, &previous, &status)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "凭据不存在")
		}
		if e != nil {
			return nil, e
		}
		if _, ok := o["name"]; !ok {
			name = previous
		}
		if v, ok := o["status"]; ok {
			if v != "ACTIVE" && v != "DISABLED" {
				return nil, reject(400, "无效凭据状态")
			}
			reactivated = status == "DISABLED" && v == "ACTIVE"
			status = v.(string)
		}
	} else {
		id = uuid.NewString()
	}
	if !validText(name, 1, 100) || !slices.Contains(types, kind) {
		return nil, reject(400, "无效凭据名称或类型")
	}
	_, rotated := o["secret"]
	var ct secrets.Envelope
	if rotated || !edit {
		raw, ok := o["secret"].(map[string]any)
		if !ok || len(raw) == 0 || len(raw) > 10 {
			return nil, reject(400, "凭据内容无效")
		}
		values := map[string]string{}
		for k, v := range raw {
			s, ok := v.(string)
			if !ok || !validText(s, 0, 100000) {
				return nil, reject(400, "凭据内容无效")
			}
			values[k] = s
		}
		key := map[string]string{"SSH_PASSWORD": "password", "SSH_KEY": "privateKey", "GIT_TOKEN": "token", "API_KEY": "apiKey"}[kind]
		if kind == "API_KEY" && isNodeBearer(values[key]) {
			return nil, reject(400, "不能将设备令牌用作平台凭据")
		}
		if key != "" && values[key] == "" {
			return nil, reject(400, "凭据缺少 "+key)
		}
		if err := q.distinctGitKey(kind, values); err != nil {
			return nil, err
		}
		ct, e = a.Vault.Seal(values)
		if e != nil {
			return nil, e
		}
	} else if reactivated {
		// The nonce is also the authorization version held by in-flight
		// checks and queued tasks. Re-enabling must not resurrect that version.
		var old secrets.Envelope
		if e = q.row("select ciphertext,nonce,auth_tag from credentials where id=?", id).Scan(&old.Ciphertext, &old.Nonce, &old.Tag); e != nil {
			return nil, e
		}
		values, err := a.Vault.Open(old)
		if err != nil {
			return nil, reject(409, "凭据内容不可用，请提供新的密钥材料后启用")
		}
		if err := q.distinctGitKey(kind, values); err != nil {
			return nil, err
		}
		ct, e = a.Vault.Seal(values)
		if e != nil {
			return nil, e
		}
	}
	action := "credential.create"
	if !edit {
		description := ""
		if o["metadata"] != nil {
			m, ok := o["metadata"].(map[string]any)
			if !ok {
				return nil, reject(400, "元数据无效")
			}
			for k, v := range m {
				s, ok := v.(string)
				if !ok || secretMeta.MatchString(k) {
					return nil, reject(400, "元数据不能保存敏感值")
				}
				if k == "description" {
					description = s
				}
			}
		}
		meta, _ := json.Marshal(object{"description": description})
		_, e = q.exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,key_version,metadata_json,status,created_by,created_at,updated_at) values(?,?,?,?,?,?,'v1',?,'ACTIVE',?,?,?)", id, name, kind, ct.Ciphertext, ct.Nonce, ct.Tag, string(meta), q.user.ID, now(), now())
	} else {
		action = "credential.update"
		_, e = q.exec("update credentials set name=?,status=?,updated_at=? where id=?", name, status, now(), id)
		if e == nil && (rotated || reactivated) {
			_, e = q.exec("update credentials set ciphertext=?,nonce=?,auth_tag=?,key_version='v1' where id=?", ct.Ciphertext, ct.Nonce, ct.Tag, id)
		}
		_, changed := o["status"]
		if e == nil && (rotated || changed) {
			if kind == gitssh.Kind || kind == "GIT_TOKEN" || kind == "GIT_PASSWORD" || kind == "USERNAME_PASSWORD" {
				if _, e = q.exec("update repositories set branch_cache_json=null,branch_checked_at=null,branch_error=null,branch_request_id=null where credential_id=?", id); e != nil {
					return nil, e
				}
			}
			switch kind {
			case "API_KEY":
				_, e = q.exec("update node_gateways set revision=revision+1,updated_at=? where credential_id=?", now(), id)
				if e == nil {
					_, e = q.exec("update node_endpoints set revision=revision+1,updated_at=? where credential_id=?", now(), id)
				}
			case "SSH_PASSWORD", "SSH_KEY":
				if rotated || status == "DISABLED" {
					_, e = q.exec("update servers set automatic_execution_credential_nonce=null where credential_id=? and automatic_execution_credential_nonce is not null", id)
				}
			case "GIT_TOKEN":
				_, e = q.exec("update git_sources set state='NEW',sync_id=null,cache_nonce=null where credential_id=?", id)
			case "USERNAME_PASSWORD", "DOCKER_REGISTRY":
				_, e = q.exec("update registries set cache_revision=cache_revision+1 where credential_id=?", id)
				if e == nil {
					_, e = q.exec("delete from registry_repositories where registry_id in(select id from registries where credential_id=?)", id)
				}
			}
		}
	}
	if e != nil {
		return nil, e
	}
	if e = q.audit(action, "credential", id, nil); e != nil {
		return nil, e
	}
	rows, e := q.rows("select "+credFields+" from credentials where id=?", id)
	if e != nil {
		return nil, e
	}
	return rows[0], nil
}
