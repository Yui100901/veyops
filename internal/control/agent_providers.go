package control

import (
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) agentProviderRoutes(r chi.Router) {
	a.direct(r, "POST", "ai/providers/{id}/test", 201, admin, (*request).probeProvider)
	a.route(r, "GET", "ai/providers", 200, signed, signedSnapshot((*request).listProviders))
	a.route(r, "PUT", "ai/providers/order", 200, admin, (*request).saveProviderOrder)
	a.route(r, "POST", "ai/providers", 201, admin, (*request).saveProvider)
	a.route(r, "PATCH", "ai/providers/{id}", 200, admin, (*request).saveProvider)
	a.route(r, "DELETE", "ai/providers/{id}", 200, admin, (*request).deleteProvider)
}

func (q *request) providerRows(id string, order []string) ([]object, error) {
	query := `select p.id,p.name,p.base_url as "baseUrl",p.model,p.credential_id as "credentialId",p.timeout_seconds as "timeoutSeconds",p.created_at as "createdAt",c.status as credential_status from ai_providers p left join credentials c on p.credential_id=c.id and c.type='API_KEY'`
	var args []any
	if id != "" {
		query += " where p.id=?"
		args = append(args, id)
	}
	rows, err := q.rows(query+" order by p.created_at,p.id", args...)
	if err != nil {
		return nil, err
	}
	ranks := make(map[string]int, len(order))
	for i, id := range order {
		ranks[id] = i + 1
	}
	for _, r := range rows {
		priority := ranks[field(r, "id")]
		r["priority"] = priority
		r["enabled"] = priority > 0
		r["configured"] = r["credential_status"] == "ACTIVE"
		delete(r, "credential_status")
	}
	// Keep disabled entries in the existing creation order after all enabled models.
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i]["priority"].(int), rows[j]["priority"].(int)
		return a > 0 && (b == 0 || a < b)
	})
	return rows, nil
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
	if err = q.lock(providerSelectionLock); err != nil {
		return nil, err
	}
	order, err := q.providerOrder()
	if err != nil {
		return nil, err
	}
	r := object{"timeoutSeconds": int64(60), "enabled": false}
	if !create {
		rows, err := q.providerRows(id, order)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, reject(404, "AI Provider 不存在")
		}
		r = rows[0]
	}
	wasEnabled := r["enabled"] == true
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
		if q.api.Vault == nil {
			return nil, reject(503, "凭据服务不可用")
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
	if credential != r["credentialId"] || enabled && !wasEnabled {
		if err = q.requireProviderKey(credential); err != nil {
			return nil, err
		}
	}
	action := "ai.provider.update"
	details := object{}
	if create {
		id = uuid.NewString()
		action = "ai.provider.create"
		details["enabled"] = enabled
		_, err = q.exec("insert into ai_providers(id,name,base_url,model,credential_id,timeout_seconds,enabled,created_at) values(?,?,?,?,?,?,0,?)", id, r["name"], endpoint, r["model"], credential, timeout, now())
	} else {
		if body["enabled"] != nil {
			details["enabled"] = enabled
		}
		_, err = q.exec("update ai_providers set name=?,base_url=?,model=?,credential_id=?,timeout_seconds=? where id=?", r["name"], endpoint, r["model"], credential, timeout, id)
	}
	if err != nil {
		return nil, err
	}
	order, err = q.setProviderEnabled(order, id, enabled)
	if err != nil {
		return nil, err
	}
	if err = q.audit(action, "ai_provider", id, details); err != nil {
		return nil, err
	}
	rows, err := q.providerRows(id, order)
	if err != nil {
		return nil, err
	}
	return rows[0], nil
}

func (q *request) deleteProvider() (any, error) {
	id := chi.URLParam(q.Request, "id")
	if err := q.lock(providerSelectionLock); err != nil {
		return nil, err
	}
	order, err := q.providerOrder()
	if err != nil {
		return nil, err
	}
	err = q.row("delete from ai_providers where id=? returning id", id).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "AI Provider 不存在")
	}
	if err != nil {
		return nil, err
	}
	if _, err = q.setProviderEnabled(order, id, false); err != nil {
		return nil, err
	}
	return object{"success": true}, q.audit("ai.provider.delete", "ai_provider", id, nil)
}
