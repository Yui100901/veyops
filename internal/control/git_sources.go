package control

import (
	"database/sql"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

var accountPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func repoURL(s string) (string, error) {
	if s == "" || strings.ContainsAny(s, "?#\\") || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", reject(400, "仓库地址不能包含凭据、查询或片段")
	}
	u, e := url.Parse(s)
	if e != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", reject(400, "仓库查询需要有效的 HTTP(S) 克隆地址")
	}
	u.Host = strings.ToLower(u.Host)
	if u.Scheme == "https" && u.Port() == "443" || u.Scheme == "http" && u.Port() == "80" {
		u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}

const sources = `select s.*,c.nonce,c.status as credential_status from git_sources s left join credentials c on c.id=s.credential_id`

func state(s object) string {
	if s["enabled"] != int64(1) {
		return "DISABLED"
	}
	if s["credential_id"] != nil && s["credential_status"] != "ACTIVE" {
		return "DENIED"
	}
	if s["state"] == "READY" && s["cache_nonce"] != s["nonce"] {
		return "NEW"
	}
	if s["state"] == "SYNCING" {
		at, _ := s["started_at"].(int64)
		if at < now()-150000 {
			return "PARTIAL"
		}
	}
	return field(s, "state")
}
func (q *request) source(id string) (object, error) {
	rows, e := q.rows(sources+" where s.id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 || rows[0]["enabled"] != int64(1) {
		return nil, reject(404, "Git 来源不可用")
	}
	return rows[0], nil
}
func (q *request) readableSource(id string) (object, error) {
	s, e := q.source(id)
	if e != nil {
		return nil, e
	}
	switch state(s) {
	case "READY":
		return s, nil
	case "DENIED":
		return nil, reject(409, "Git 来源凭据已失效或无权访问")
	default:
		return nil, reject(409, "仓库摘要尚未就绪，请管理员刷新来源")
	}
}
func (a *API) gitRoutes(r chi.Router) {
	a.route(r, "GET", "git-sources", 200, operator, func(q *request) (any, error) {
		rs, e := q.rows(sources + " order by s.name,s.id")
		if e != nil {
			return nil, e
		}
		out := []object{}
		for _, v := range rs {
			if q.user.Role != "ADMIN" && v["enabled"] != int64(1) {
				continue
			}
			dto := object{"id": v["id"], "name": v["name"], "provider": v["provider"], "instance": v["instance"], "account": v["account"], "state": state(v), "lastSuccess": v["last_success"]}
			if q.user.Role == "ADMIN" {
				dto["credentialId"] = v["credential_id"]
				dto["enabled"] = v["enabled"] == int64(1)
				dto["sharePrivate"] = v["share_private"] == int64(1)
			}
			out = append(out, dto)
		}
		return out, nil
	})
	a.route(r, "POST", "git-sources", 201, admin, saveSource)
	a.route(r, "PATCH", "git-sources/{id}", 200, admin, saveSource)
	a.route(r, "GET", "projects/{id}/git-sources/{source}/repositories", 200, operator, catalogPage)
	a.branchRoutes(r)
	a.direct(r, "POST", "projects/{id}/git-sources/{source}/repositories", 201, operator, a.importAndRefresh)
	a.direct(r, "POST", "git-sources/{id}/refresh", 201, admin, a.refresh)
}
func flag(b bool) int {
	if b {
		return 1
	}
	return 0
}
func saveSource(q *request) (any, error) {
	o, e := q.body("name", "provider", "instance", "account", "credentialId", "sharePrivate", "enabled")
	if e != nil {
		return nil, e
	}
	name := strings.TrimSpace(field(o, "name"))
	account, ok := o["account"].(string)
	if !ok {
		return nil, reject(400, "账号无效")
	}
	account = strings.TrimSpace(account)
	provider := field(o, "provider")
	share, sok := o["sharePrivate"].(bool)
	enabled, eok := o["enabled"].(bool)
	addr, e := repoURL(strings.TrimSpace(field(o, "instance")))
	if e != nil {
		return nil, e
	}
	addr = strings.TrimRight(addr, "/")
	if !sok || !eok || !validText(name, 1, 100) || len(addr) > 2048 || len(account) > 255 || account != "" && !accountPattern.MatchString(account) || account == "" && o["credentialId"] == nil || (provider != "GITEA" && provider != "GITLAB" && provider != "GITHUB") {
		return nil, reject(400, "请填写名称和有效的账号；当前认证账号需要 API 凭据")
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	if o["credentialId"] != nil {
		sql := "select exists(select 1 from credentials where id=? and type='GIT_TOKEN'"
		if enabled {
			sql += " and status='ACTIVE'"
		}
		var available bool
		if e = q.row(sql+")", field(o, "credentialId")).Scan(&available); e != nil {
			return nil, e
		}
		if !available {
			return nil, reject(400, "请选择有效的只读 Git Token")
		}
	}
	id := chi.URLParam(q.Request, "id")
	action := "git.source.create"
	if id == "" {
		id = uuid.NewString()
		_, e = q.exec("insert into git_sources(id,name,provider,instance,account,credential_id,share_private,enabled,state) values(?,?,?,?,?,?,?,?,'NEW')", id, name, provider, addr, account, o["credentialId"], flag(share), flag(enabled))
	} else {
		action = "git.source.update"
		rs, e := q.rows(sources+" where s.id=?", id)
		if e != nil {
			return nil, e
		}
		if len(rs) == 0 {
			return nil, reject(404, "Git 来源不存在")
		}
		s := rs[0]
		if s["provider"] != provider || s["instance"] != addr {
			return nil, reject(400, "更换实例请新建 Git 来源")
		}
		extra := ""
		if s["account"] != account || s["credential_id"] != o["credentialId"] || s["enabled"] != int64(flag(enabled)) {
			extra = ",state='NEW',sync_id=null,started_at=null,cache_nonce=null,last_success=null"
		}
		_, e = q.exec("update git_sources set name=?,account=?,credential_id=?,share_private=?,enabled=?"+extra+" where id=?", name, account, o["credentialId"], flag(share), flag(enabled), id)
		if e != nil {
			return nil, e
		}
	}
	if e != nil {
		return nil, e
	}
	return object{"id": id}, q.audit(action, "gitSource", id, nil)
}
func (q *request) project(id string) error {
	var found string
	e := q.row("select id from projects where id=? and id<>? and deleted_at is null", id, systemProject).Scan(&found)
	if errors.Is(e, sql.ErrNoRows) {
		return reject(404, "项目不存在")
	}
	return e
}
