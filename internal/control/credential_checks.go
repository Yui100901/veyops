package control

import (
	"context"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type usageBinding struct {
	row   object
	stamp string
}

func (q *request) checkBinding(id, kind, target string) (usageBinding, error) {
	var query string
	switch kind {
	case "server":
		query = "select s.host,s.port,s.username,s.host_key_fingerprint"
	case "registry":
		query = "select s.registry_url"
	case "repo":
		query = "select s.clone_url,s.project_id"
	default:
		return usageBinding{}, reject(400, "检查对象无效")
	}
	query += ",c.type,c.nonce,c.auth_tag,c.ciphertext from "
	switch kind {
	case "server":
		query += "servers s join credentials c on c.id=s.credential_id where s.is_active=1 and c.type in ('SSH_PASSWORD','SSH_KEY')"
	case "registry":
		query += "registries s join credentials c on c.id=s.credential_id where 1=1"
	case "repo":
		query += "repositories s join credentials c on c.id=s.credential_id join projects p on p.id=s.project_id where s.archived_at is null and p.deleted_at is null and p.id<>?"
	}
	var args []any
	if kind == "repo" {
		args = append(args, systemProject)
	}
	args = append(args, target, id)
	rows, e := q.rows(query+" and s.id=? and c.id=? and c.status='ACTIVE' and c.type<>'ENVIRONMENT_VARIABLE'", args...)
	if e != nil {
		return usageBinding{}, e
	}
	if len(rows) != 1 {
		return usageBinding{}, reject(409, "凭据绑定已变化或已停用")
	}
	r := rows[0]
	// The TypeScript reader hashes the selected columns in this exact order.
	var data any
	switch kind {
	case "server":
		data = struct {
			Host     any `json:"host"`
			Port     any `json:"port"`
			Username any `json:"username"`
			Key      any `json:"host_key_fingerprint"`
		}{r["host"], r["port"], r["username"], r["host_key_fingerprint"]}
	case "registry":
		data = struct {
			URL any `json:"registry_url"`
		}{r["registry_url"]}
	case "repo":
		data = struct {
			URL     any `json:"clone_url"`
			Project any `json:"project_id"`
		}{r["clone_url"], r["project_id"]}
	}
	return usageBinding{r, selectionHash([]any{r["nonce"], data})}, nil
}

func (b usageBinding) verify(ctx context.Context, kind string, vault *secrets.Vault) string {
	r := b.row
	if vault == nil {
		return "FAILED"
	}
	values, err := vault.Open(secrets.Envelope{Ciphertext: field(r, "ciphertext"), Nonce: field(r, "nonce"), Tag: field(r, "auth_tag")})
	if err != nil {
		return "FAILED"
	}
	switch kind {
	case "registry":
		switch r["type"] {
		case "DOCKER_REGISTRY", "USERNAME_PASSWORD":
		default:
			return "FAILED"
		}
		reach, auth := registryapi.Verify(ctx, field(r, "registry_url"), values["username"], values["password"], nil)
		if auth {
			return "VERIFIED"
		}
		if reach {
			return "UNCONFIRMED"
		}
	case "repo":
		if r["type"] == gitssh.Kind {
			id, err := gitssh.New(values)
			if err != nil || !id.Matches(field(r, "clone_url")) {
				return "FAILED"
			}
			if b, e := id.Advertisement(ctx); e == nil {
				if _, e := advertised(b, ""); e == nil {
					return "ACCESSIBLE"
				}
			}
			return "FAILED"
		}
		address, err := repoURL(field(r, "clone_url"))
		if err != nil {
			return "FAILED"
		}
		user, password := values["username"], values["token"]
		if user == "" {
			user = "oauth2"
		}
		if password == "" {
			password = values["password"]
		}
		if password != "" && !strings.ContainsAny(user+password, "\r\n\x00") {
			if _, e := getRefs(ctx, address, user, password); e == nil {
				return "ACCESSIBLE"
			}
		}
	}
	return "FAILED"
}
func (a *API) verifyUsage(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	o, e := q.body("kind", "target")
	if e != nil {
		return nil, e
	}
	kind, target := field(o, "kind"), field(o, "target")
	if _, e := uuid.Parse(id); e != nil {
		return nil, reject(400, "凭据编号无效")
	}
	if _, e := uuid.Parse(target); e != nil {
		return nil, reject(400, "检查对象编号无效")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	var address string
	if kind == "server" {
		b, err := q.checkBinding(id, kind, target)
		if err != nil {
			return nil, err
		}
		address = b.sshAddress()
		release, err := a.Connections.Acquire(ctx, address, false)
		if err != nil {
			return nil, reject(503, "连接检查繁忙")
		}
		defer release()
	}
	select {
	case a.probeSlots <- struct{}{}:
		defer func() { <-a.probeSlots }()
	case <-ctx.Done():
		return nil, reject(503, "连接检查繁忙")
	}
	before, e := q.checkBinding(id, kind, target)
	if e != nil {
		return nil, e
	}
	status := "FAILED"
	var sample serverSample
	if kind == "server" {
		if before.sshAddress() != address {
			return nil, reject(409, "服务器配置已变化，请重新检测")
		}
		sample = probeBoundServer(ctx, before, a.Vault)
		if sample.err == nil {
			status = "VERIFIED"
		}
	} else {
		status = before.verify(ctx, kind, a.Vault)
	}
	return q.write(admin, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		current, e := q.checkBinding(id, kind, target)
		if e != nil {
			return nil, e
		}
		if current.stamp != before.stamp {
			return nil, reject(409, "验证期间配置已变化，请重新核对")
		}
		t := now()
		if kind == "server" {
			if e = q.recordSample(target, t, sample); e != nil {
				return nil, e
			}
		}
		if kind == "registry" {
			if e = q.audit("registry.test", "registry", target, object{"success": status != "FAILED", "authenticated": status == "VERIFIED"}); e != nil {
				return nil, e
			}
		}
		if _, e = q.exec("insert into credential_usage_checks(credential_id,consumer,stamp,status,checked_at) values(?,?,?,?,?) on conflict(credential_id,consumer) do update set stamp=excluded.stamp,status=excluded.status,checked_at=excluded.checked_at", id, kind+"/"+target, before.stamp, status, t); e != nil {
			return nil, e
		}
		if e = q.audit("credential.usage.check", "credential", id, object{"kind": kind, "target": target, "status": status}); e != nil {
			return nil, e
		}
		return object{"status": status, "checkedAt": t}, nil
	})
}
