package control

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) agentProviderRoutes(r chi.Router) {
	a.direct(r, "POST", "ai/providers/{id}/test", 201, admin, (*request).probeProvider)
	a.route(r, "GET", "ai/providers", 200, signed, func(q *request) (any, error) { return q.providerRows("") })
	a.route(r, "POST", "ai/providers", 201, admin, (*request).saveProvider)
	a.route(r, "PATCH", "ai/providers/{id}", 200, admin, (*request).saveProvider)
	a.route(r, "DELETE", "ai/providers/{id}", 200, admin, (*request).deleteProvider)
}

func (q *request) providerRows(id string) ([]object, error) {
	query := `select p.id,p.name,p.base_url as "baseUrl",p.model,p.credential_id as "credentialId",p.timeout_seconds as "timeoutSeconds",p.enabled,p.created_at as "createdAt",c.status as credential_status from ai_providers p left join credentials c on p.credential_id=c.id`
	var args []any
	if id != "" {
		query += " where p.id=?"
		args = append(args, id)
	}
	rows, err := q.rows(query+" order by p.created_at,p.id", args...)
	for _, r := range rows {
		r["enabled"] = r["enabled"] == int64(1)
		r["configured"] = r["credential_status"] == "ACTIVE"
		delete(r, "credential_status")
	}
	return rows, err
}

func (q *request) newProviderCredential(vault *secrets.Vault, name, key string) (string, error) {
	env, err := vault.Seal(map[string]string{"apiKey": key})
	if err != nil {
		return "", err
	}
	id, t := uuid.NewString(), now()
	_, err = q.exec(`insert into credentials(id,name,type,ciphertext,nonce,auth_tag,key_version,metadata_json,status,created_by,created_at,updated_at) values(?,?,'API_KEY',?,?,?,'v1','{}','ACTIVE',?,?,?)`, id, "AI · "+name, env.Ciphertext, env.Nonce, env.Tag, q.user.ID, t, t)
	if err != nil {
		return "", err
	}
	return id, q.audit("credential.create", "credential", id, nil)
}

func (q *request) saveProvider() (any, error) {
	body, err := q.body("name", "model", "baseUrl", "apiKey", "credentialId", "enabled", "timeoutSeconds")
	if err != nil {
		return nil, err
	}
	id := chi.URLParam(q.Request, "id")
	create := id == ""
	if err = q.lock("ai:provider-selection-lock"); err != nil {
		return nil, err
	}
	r := object{"timeoutSeconds": int64(60), "enabled": false}
	if !create {
		rows, err := q.providerRows(id)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, reject(404, "AI Provider 不存在")
		}
		r = rows[0]
	}
	for _, k := range []string{"name", "model", "baseUrl", "timeoutSeconds", "enabled"} {
		if v := body[k]; v != nil {
			r[k] = v
		}
	}
	if !validText(field(r, "name"), 1, 100) || !validText(field(r, "model"), 1, 120) {
		return nil, reject(400, "Provider 名称或模型无效")
	}
	endpoint, err := providerURL(field(r, "baseUrl"))
	if err != nil {
		return nil, reject(400, "AI Base URL 无效或未获准使用 HTTP")
	}
	timeout, _ := r["timeoutSeconds"].(int64)
	if v := body["timeoutSeconds"]; v != nil {
		n, ok := v.(float64)
		timeout = int64(n)
		if !ok || float64(timeout) != n {
			return nil, reject(400, "模型超时时间无效")
		}
	}
	if timeout < 5 || timeout > 180 {
		return nil, reject(400, "模型超时时间无效")
	}
	enabled, ok := r["enabled"].(bool)
	if !ok {
		return nil, reject(400, "enabled 无效")
	}
	credential := r["credentialId"]
	if key, provided := body["apiKey"]; provided && key != nil {
		k, ok := key.(string)
		if !ok || !validText(k, 1, 4096) || strings.TrimSpace(k) == "" || body["credentialId"] != nil {
			return nil, reject(400, "API Key 或凭据引用无效")
		}
		name := field(body, "name")
		if name == "" {
			name = "Provider"
		}
		credential, err = q.newProviderCredential(q.api.Vault, name, k)
		if err != nil {
			return nil, err
		}
	} else if ref := body["credentialId"]; ref != nil {
		c, ok := ref.(string)
		if !ok || uuid.Validate(c) != nil {
			return nil, reject(400, "凭据引用无效")
		}
		credential = c
	}
	if create && body["enabled"] == nil && credential != nil {
		if err = q.row("select not exists(select 1 from ai_providers p left join credentials c on c.id=p.credential_id where p.enabled=1 or c.status='ACTIVE')").Scan(&enabled); err != nil {
			return nil, err
		}
	}
	if body["credentialId"] != nil || (enabled && (create || body["enabled"] == true)) {
		var found bool
		if err = q.row("select exists(select 1 from credentials where id=? and type='API_KEY' and status='ACTIVE')", credential).Scan(&found); err != nil {
			return nil, err
		}
		if !found {
			return nil, reject(400, "请选择启用的 API_KEY 凭据")
		}
	}
	active := 0
	if enabled {
		active = 1
	}
	if active == 1 && (create || body["enabled"] == true) {
		if _, err = q.exec("update ai_providers set enabled=0 where enabled=1 and id<>?", id); err != nil {
			return nil, err
		}
	}
	action := "ai.provider.update"
	details := object{}
	if create {
		id = uuid.NewString()
		action = "ai.provider.create"
		details["enabled"] = enabled
		_, err = q.exec("insert into ai_providers(id,name,base_url,model,credential_id,timeout_seconds,enabled,created_at) values(?,?,?,?,?,?,?,?)", id, r["name"], endpoint, r["model"], credential, timeout, active, now())
	} else {
		if body["enabled"] != nil {
			details["enabled"] = enabled
		}
		_, err = q.exec("update ai_providers set name=?,base_url=?,model=?,credential_id=?,timeout_seconds=?,enabled=? where id=?", r["name"], endpoint, r["model"], credential, timeout, active, id)
	}
	if err != nil {
		return nil, err
	}
	if err = q.audit(action, "ai_provider", id, details); err != nil {
		return nil, err
	}
	rows, err := q.providerRows(id)
	if err != nil {
		return nil, err
	}
	return rows[0], nil
}

func (q *request) deleteProvider() (any, error) {
	id := chi.URLParam(q.Request, "id")
	if err := q.lock("ai:provider-selection-lock"); err != nil {
		return nil, err
	}
	err := q.row("delete from ai_providers where id=? returning id", id).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "AI Provider 不存在")
	}
	if err != nil {
		return nil, err
	}
	return object{"success": true}, q.audit("ai.provider.delete", "ai_provider", id, nil)
}
