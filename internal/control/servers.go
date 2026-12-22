package control

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/hostkey"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const hostSelect = `select s.id,s.name,s.host,s.port,s.username,s.docker_socket_path as "dockerSocketPath",s.credential_id as "credentialId",coalesce(s.host_key_fingerprint,'') as "hostKeyFingerprint",case when s.automatic_execution_credential_nonce=c.nonce then 1 else 0 end as authorized,s.os_type as "osType",s.status,s.is_active,s.last_checked_at as "lastCheckedAt",s.tags_json,s.description,s.created_at as "createdAt",s.updated_at as "updatedAt" from servers s left join credentials c on c.id=s.credential_id and c.status='ACTIVE' and c.type in ('SSH_PASSWORD','SSH_KEY') `

func (q *request) servers(id string) ([]object, error) {
	return q.filteredServers(id, true)
}
func (q *request) filteredServers(id string, active bool) ([]object, error) {
	s := hostSelect + " where 1=1"
	if active {
		s += " and s.is_active=1"
	}
	args := []any{}
	if id != "" {
		s += " and s.id=?"
		args = append(args, id)
	}
	rows, e := q.rows(s+" order by s.created_at desc", args...)
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		var tags []string
		if e = json.Unmarshal([]byte(field(r, "tags_json")), &tags); e != nil {
			return nil, e
		}
		r["tags"] = tags
		r["active"] = r["is_active"] == int64(1)
		r["automaticExecutionEnabled"] = r["authorized"] == int64(1)
		delete(r, "authorized")
		delete(r, "is_active")
		delete(r, "tags_json")
	}
	return rows, nil
}
func (q *request) server(id string) (object, error) {
	r, e := q.servers(id)
	if e != nil {
		return nil, e
	}
	if len(r) == 0 {
		return nil, reject(404, "服务器不存在")
	}
	return r[0], nil
}

var hostname = regexp.MustCompile(`^[A-Za-z0-9:._-]{1,253}$`)
var loginName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
var fingerprint = regexp.MustCompile(`^(SHA256:[A-Za-z0-9+/]{43}=?|[a-fA-F0-9]{64})$`)
var socket = regexp.MustCompile(`^/(var/run|run(/user/[0-9]+)?)/docker\.sock$`)

func endpoint(o object) (string, int, error) {
	h := strings.ToLower(field(o, "host"))
	p := 22
	if raw, ok := o["port"]; ok {
		n, ok := raw.(float64)
		if !ok || n != float64(int(n)) || n < 1 || n > 65535 {
			return "", 0, reject(400, "SSH 端口无效")
		}
		p = int(n)
	}
	if !hostname.MatchString(h) {
		return "", 0, reject(400, "SSH 主机地址格式无效")
	}
	if strings.Contains(h, ":") {
		ip := net.ParseIP(h)
		if ip == nil {
			return "", 0, reject(400, "SSH 主机地址格式无效")
		}
		h = ip.String()
	}
	return h, p, nil
}

type previousKey struct {
	ID          string `json:"id"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Fingerprint string `json:"hostKeyFingerprint"`
}
type offer struct {
	Host        string       `json:"host"`
	Port        int          `json:"port"`
	UserID      string       `json:"userId"`
	Fingerprint string       `json:"fingerprint"`
	Expires     int64        `json:"expiresAt"`
	Previous    *previousKey `json:"previous,omitempty"`
}

func oldKey(s object) *previousKey {
	if s == nil {
		return nil
	}
	return &previousKey{field(s, "id"), field(s, "host"), int(s["port"].(int64)), field(s, "hostKeyFingerprint")}
}
func (q *request) accept(token, h string, p int, s object) (string, error) {
	var raw string
	e := q.row("delete from system_settings where key=? returning value_json", "ssh.host-key-acceptance:"+tokenHash(token)).Scan(&raw)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return "", e
	}
	var o offer
	previous := oldKey(s)
	if e != nil || json.Unmarshal([]byte(raw), &o) != nil || o.UserID != q.user.ID || o.Host != h || o.Port != p || o.Expires <= now() || (o.Previous == nil) != (previous == nil) || (previous != nil && *previous != *o.Previous) {
		return "", reject(409, "SSH 指纹确认已失效，请重新探测并确认")
	}
	return o.Fingerprint, nil
}
func (a *API) probe(q *request) (any, error) {
	o, e := q.body("host", "port", "serverId")
	if e != nil {
		return nil, e
	}
	h, p, e := endpoint(o)
	if e != nil {
		return nil, e
	}
	var previous *previousKey
	if id := field(o, "serverId"); id != "" {
		s, e := q.server(id)
		if e != nil {
			return nil, e
		}
		previous = oldKey(s)
	}
	addr := net.JoinHostPort(h, strconv.Itoa(p))
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	release, e := a.Connections.Acquire(ctx, addr, false)
	if e != nil {
		return nil, reject(503, "连接检查繁忙")
	}
	var expected string
	if previous != nil && strings.EqualFold(previous.Host, h) && previous.Port == p {
		expected = previous.Fingerprint
	}
	fp, alg, e := hostkey.Observe(ctx, addr, expected)
	release()
	if e != nil {
		return nil, reject(400, "未能读取 SSH 主机指纹，请检查连接地址、端口和网络")
	}
	return q.write(admin, false, func(q *request) (any, error) {
		b := make([]byte, 32)
		rand.Read(b)
		token := base64.RawURLEncoding.EncodeToString(b)
		expires := now() + 300000
		raw, _ := json.Marshal(offer{h, p, q.user.ID, fp, expires, previous})
		if _, e = q.exec("delete from system_settings where key like 'ssh.host-key-acceptance:%' and updated_at<=?", now()-300000); e != nil {
			return nil, e
		}
		if _, e = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?)", "ssh.host-key-acceptance:"+tokenHash(token), string(raw), now()); e != nil {
			return nil, e
		}
		out := object{"host": h, "port": p, "fingerprint": fp, "algorithm": alg, "acceptanceToken": token, "expiresAt": expires}
		if previous != nil {
			if previous.Fingerprint != "" {
				out["previousFingerprint"] = previous.Fingerprint
			}
			if strings.EqualFold(previous.Host, h) && previous.Port == p {
				out["matchesPrevious"] = hostkey.Equal(fp, previous.Fingerprint)
			}
		}
		return out, nil
	})
}
func (a *API) serverRoutes(r chi.Router) {
	a.direct(r, "POST", "servers/configuration/compare", 201, operator, (*request).compareServerConfiguration)
	a.route(r, "GET", "servers", 200, signed, func(q *request) (any, error) { return q.servers("") })
	a.route(r, "POST", "servers", 201, admin, a.saveServer)
	a.route(r, "PATCH", "servers/{id}", 200, admin, guardNodeChange("node", false, a.saveServer))
	a.direct(r, "POST", "servers/{id}/test", 201, operator, a.serverTest)
	a.direct(r, "POST", "servers/host-key/probe", 201, admin, a.probe)
	a.route(r, "POST", "servers/{id}/host-key/accept", 201, admin, guardNodeChange("node", false, a.confirmHost))
	a.route(r, "PATCH", "servers/{id}/automatic-execution", 200, admin, a.automatic)
	a.route(r, "POST", "commands/preview", 201, operator, previewCommandTargets)
	a.groupRoutes(r)
	a.savedTargets(r)
}
func (q *request) invalidateHost(id string, hostChanged bool) error {
	s := "update address_probes set revision=revision+1,current_json=null,next_at=0,lease=null,lease_until=0 where server_id=?"
	args := []any{id}
	if hostChanged {
		s += " or address_id in(select id from service_addresses where binding_server_id=?)"
		args = append(args, id)
	}
	_, e := q.exec(s, args...)
	return e
}
func (a *API) confirmHost(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	s, e := q.server(id)
	if e != nil {
		return nil, e
	}
	o, e := q.body("hostKeyAcceptanceToken")
	if e != nil {
		return nil, e
	}
	k := oldKey(s)
	fp, e := q.accept(field(o, "hostKeyAcceptanceToken"), k.Host, k.Port, s)
	if e != nil {
		return nil, e
	}
	if hostkey.Equal(fp, k.Fingerprint) {
		return s, nil
	}
	if _, e = q.exec("update servers set host_key_fingerprint=?,automatic_execution_credential_nonce=null,status='UNKNOWN',last_checked_at=null,os_type=null,updated_at=? where id=?", fp, max(now(), s["updatedAt"].(int64)+1), id); e != nil {
		return nil, e
	}
	if e = q.invalidateHost(id, false); e != nil {
		return nil, e
	}
	if e = q.audit("server.host_key.accept", "server", id, object{"previousFingerprint": k.Fingerprint, "fingerprint": fp}); e != nil {
		return nil, e
	}
	return q.server(id)
}
func (a *API) automatic(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	o, e := q.body("enabled")
	if e != nil {
		return nil, e
	}
	enabled, ok := o["enabled"].(bool)
	if !ok {
		return nil, reject(400, "无效授权状态")
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	s, e := q.server(id)
	if e != nil {
		return nil, e
	}
	var nonce any
	if enabled {
		var n string
		e = q.row("select nonce from credentials where id=? and status='ACTIVE' and type in ('SSH_PASSWORD','SSH_KEY')", s["credentialId"]).Scan(&n)
		if errors.Is(e, sql.ErrNoRows) || s["hostKeyFingerprint"] == "" {
			return nil, reject(400, "请先配置有效的 SSH 凭据和主机指纹")
		}
		if e != nil {
			return nil, e
		}
		nonce = n
	}
	if _, e = q.exec("update servers set automatic_execution_credential_nonce=?,updated_at=? where id=?", nonce, max(now(), s["updatedAt"].(int64)+1), id); e != nil {
		return nil, e
	}
	if e = q.audit("server.automatic-execution.update", "server", id, object{"enabled": enabled}); e != nil {
		return nil, e
	}
	return q.server(id)
}
func (a *API) saveServer(q *request) (any, error) {
	o, e := q.body("name", "host", "port", "username", "credentialId", "hostKeyFingerprint", "hostKeyAcceptanceToken", "tags", "description", "dockerSocketPath")
	if e != nil {
		return nil, e
	}
	return a.saveServerInput(q, o)
}

// Both entry points use the same SSH host verification, credential and
// automatic-execution invalidation transaction.
func (a *API) saveServerInput(q *request, o object) (any, error) {
	h, p, e := endpoint(o)
	if e != nil {
		return nil, e
	}
	name, user, cred := field(o, "name"), field(o, "username"), field(o, "credentialId")
	if !validText(name, 1, 100) || !loginName.MatchString(user) {
		return nil, reject(400, "服务器参数无效")
	}
	fp, tok := field(o, "hostKeyFingerprint"), field(o, "hostKeyAcceptanceToken")
	if fp != "" && !fingerprint.MatchString(fp) {
		return nil, reject(400, "主机指纹格式无效")
	}
	sock := field(o, "dockerSocketPath")
	if sock != "" && !socket.MatchString(sock) {
		return nil, reject(400, "Docker socket 路径无效")
	}
	tags := []string{}
	if v, has := o["tags"]; has {
		rs, ok := v.([]any)
		if !ok || len(rs) > 20 {
			return nil, reject(400, "标签无效")
		}
		for _, r := range rs {
			s, ok := r.(string)
			if !ok || !validText(s, 0, 64) {
				return nil, reject(400, "标签无效")
			}
			tags = append(tags, s)
		}
	}
	raw, _ := json.Marshal(tags)
	desc := field(o, "description")
	if !validText(desc, 0, 2000) {
		return nil, reject(400, "服务器描述无效")
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	var valid bool
	if e = q.row("select exists(select 1 from credentials where id=? and status='ACTIVE' and type in ('SSH_PASSWORD','SSH_KEY'))", cred).Scan(&valid); e != nil {
		return nil, e
	}
	if !valid {
		return nil, reject(400, "请选择启用的 SSH 凭据")
	}
	id := chi.URLParam(q.Request, "id")
	if id == "" {
		if (tok == "") == (fp == "") {
			return nil, reject(400, "请核对并确认主机指纹")
		}
		if tok != "" {
			fp, e = q.accept(tok, h, p, nil)
			if e != nil {
				return nil, e
			}
		}
		id = uuid.NewString()
		if sock == "" {
			sock = "/var/run/docker.sock"
		}
		_, e = q.exec("insert into servers(id,name,host,port,username,docker_socket_path,credential_id,host_key_fingerprint,tags_json,description,is_active,created_at,updated_at) values(?,?,?,?,?,?,?,?,?,?,1,?,?)", id, name, h, p, user, sock, cred, fp, string(raw), desc, now(), now())
		if e != nil {
			return nil, e
		}
		e = q.audit("server.create", "server", id, object{"host": h, "port": p, "fingerprint": fp})
	} else {
		s, e := q.server(id)
		if e != nil {
			return nil, e
		}
		ep := !strings.EqualFold(h, field(s, "host")) || int64(p) != s["port"]
		if ep {
			if tok == "" || fp != "" {
				return nil, reject(400, "已更改 SSH 地址或端口，请重新探测并确认主机指纹")
			}
			fp, e = q.accept(tok, h, p, s)
			if e != nil {
				return nil, e
			}
		} else {
			old := field(s, "hostKeyFingerprint")
			if tok != "" || fp != "" && !hostkey.Equal(fp, old) {
				return nil, reject(400, "请使用主机指纹的独立确认操作")
			}
			fp = old
		}
		if sock == "" {
			sock = field(s, "dockerSocketPath")
		}
		if _, ok := o["description"]; !ok {
			desc = field(s, "description")
		}
		changed := ep || sock != s["dockerSocketPath"] || user != s["username"] || cred != s["credentialId"]
		extra := ""
		if changed {
			extra = ",status='UNKNOWN',last_checked_at=null,os_type=null,automatic_execution_credential_nonce=null"
		}
		if _, e = q.exec("update servers set name=?,host=?,port=?,username=?,docker_socket_path=?,credential_id=?,host_key_fingerprint=?,tags_json=?,description=?,updated_at=?"+extra+" where id=?", name, h, p, user, sock, cred, fp, string(raw), desc, max(now(), s["updatedAt"].(int64)+1), id); e != nil {
			return nil, e
		}
		if changed {
			if e = q.invalidateHost(id, h != s["host"]); e != nil {
				return nil, e
			}
		}
		if e = q.audit("server.update", "server", id, nil); e != nil {
			return nil, e
		}
	}
	if e != nil {
		return nil, e
	}
	return q.server(id)
}
