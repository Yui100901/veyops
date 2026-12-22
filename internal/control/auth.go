package control

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

type User struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	Role        string `json:"role"`
	MustChange  bool   `json:"mustChangePassword"`
	Recommended bool   `json:"passwordChangeRecommended"`
	Restricted  bool   `json:"restricted,omitempty"`
}

func tokenHash(t string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(t))) }
func (q *request) authorize(p policy, locked bool) error {
	if len(q.token) != 64 {
		return reject(401, "请先登录")
	}
	suffix := ""
	if locked && q.api.Database.Dialect == "postgres" {
		// Serialize role changes and revocations, but permit the KEY SHARE
		// lock taken by a graph worker inserting a notice for this user.
		// Otherwise that worker can hold the graph lock while a new
		// submission holds the user lock and waits for the graph.
		suffix = " for no key update of u for update of s"
	}
	var u User
	var must, rem int
	e := q.row("select u.id,u.username,u.role,u.must_change_password,u.password_change_recommended,exists(select 1 from system_settings rs where rs.key='access:user:'||u.id) from users u join auth_sessions s on s.user_id=u.id where u.status='ACTIVE' and s.token_hash=? and s.expires_at>? and s.revoked_at is null"+suffix, tokenHash(q.token), now()).Scan(&u.ID, &u.Username, &u.Role, &must, &rem, &u.Restricted)
	if errors.Is(e, sql.ErrNoRows) {
		return reject(401, "登录已过期，请重新登录")
	}
	if e != nil {
		return e
	}
	u.MustChange = must == 1
	u.Recommended = rem == 1
	if u.MustChange && p != unrestrictedPassword {
		return reject(403, "首次登录必须先修改密码")
	}
	if u.Restricted && !q.resourceRoute {
		return reject(403, "请从授权工作台访问已分配的资源")
	}
	if (p == admin && u.Role != "ADMIN") || (p == operator && u.Role != "ADMIN" && u.Role != "OPERATOR") {
		return reject(403, "当前角色无权执行此操作")
	}
	q.user = u
	return nil
}
func (a *API) authRoutes(r chi.Router) {
	a.route(r, "GET", "auth/status", 200, public, func(q *request) (any, error) {
		var exists bool
		e := q.row("select exists(select 1 from users)").Scan(&exists)
		return object{"initialized": exists}, e
	})
	a.route(r, "POST", "auth/login", 201, public, a.login)
	a.route(r, "GET", "auth/me", 200, unrestrictedPassword, func(q *request) (any, error) { return q.user, nil })
	a.route(r, "POST", "auth/logout", 201, unrestrictedPassword, func(q *request) (any, error) {
		if _, e := q.exec("update auth_sessions set revoked_at=? where token_hash=?", now(), tokenHash(q.token)); e != nil {
			return nil, e
		}
		q.clearCookie()
		return success(), q.audit("auth.logout", "user", q.user.ID, nil)
	})
	a.route(r, "POST", "auth/dismiss-password-reminder", 200, signed, func(q *request) (any, error) {
		if _, e := q.exec("update users set password_change_recommended=0,updated_at=? where id=? and password_change_recommended=1", now(), q.user.ID); e != nil {
			return nil, e
		}
		return success(), q.audit("auth.dismiss_password_reminder", "user", q.user.ID, nil)
	})
	a.passwordRoute(r, "auth/change-password", 200, unrestrictedPassword)
	a.userRoutes(r)
	a.resourcePolicyRoutes(r)
	a.resourceRunRoutes(r)
	a.releaseProtectionRoutes(r)
	a.releaseApprovalRoutes(r)
}
func validText(s string, min, max int) bool {
	n := utf8.RuneCountInString(s)
	return n >= min && n <= max
}
func (q *request) clearCookie() {
	q.cookie = &http.Cookie{Name: "veyops_session", Path: "/", HttpOnly: true, Secure: q.api.Secure, SameSite: http.SameSiteStrictMode, Expires: time.Unix(1, 0), MaxAge: -1}
}
func (a *API) login(q *request) (any, error) {
	if !a.gate.admit(q.RemoteAddr) {
		return nil, reject(429, "请求过于频繁，请稍后重试")
	}
	o, e := q.body("username", "password")
	if e != nil {
		return nil, e
	}
	name, pw := field(o, "username"), field(o, "password")
	if !validText(name, 2, 64) || !validText(pw, 1, 256) {
		return nil, reject(400, "登录参数无效")
	}
	var uid, stored, status string
	e = q.row("select id,password_hash,status from users where username=?", name).Scan(&uid, &stored, &status)
	if errors.Is(e, sql.ErrNoRows) {
		stored = dummy
	} else if e != nil {
		return nil, e
	}
	ok, e := a.matches(q.Context(), pw, stored)
	if e != nil {
		return nil, e
	}
	if !ok || uid == "" || status != "ACTIVE" {
		if e = q.audit("auth.login_failed", "user", nil, nil); e != nil {
			return nil, e
		}
		return nil, reject(401, "用户名或密码错误")
	}
	tx, e := a.Database.BeginTx(q.Context(), nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	q.tx = tx
	var u User
	var must, rem int
	e = q.row("update users set password_hash=password_hash where id=? and status='ACTIVE' and password_hash=? returning id,username,role,must_change_password,password_change_recommended", uid, stored).Scan(&u.ID, &u.Username, &u.Role, &must, &rem)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, reject(401, "用户名或密码错误")
	}
	if e != nil {
		return nil, e
	}
	u.MustChange = must == 1
	u.Recommended = rem == 1
	if e = q.row("select exists(select 1 from system_settings where key=?)", resourceUserPrefix+u.ID).Scan(&u.Restricted); e != nil {
		return nil, e
	}
	q.user = u
	token := randomHex(32)
	expiry := time.Now().Add(12 * time.Hour)
	_, e = q.exec("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values(?,?,?,?,?)", uuid.NewString(), uid, tokenHash(token), expiry.UnixMilli(), now())
	if e != nil {
		return nil, e
	}
	if e = q.audit("auth.login", "user", uid, nil); e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	q.cookie = &http.Cookie{Name: "veyops_session", Value: token, Path: "/", HttpOnly: true, Secure: a.Secure, SameSite: http.SameSiteStrictMode, Expires: expiry}
	return u, nil
}

//go:embed templates.json
var templateData []byte

// Initialize creates the first account, template versions and audit in one transaction.
// A generated password is returned only to the process that committed the new account.
func (a *API) Initialize(ctx context.Context, password string) (string, error) {
	var exists bool
	if e := a.Database.QueryRowContext(ctx, "select exists(select 1 from users)").Scan(&exists); e != nil || exists {
		return "", e
	}
	generated := ""
	if password == "" {
		password = randomHex(24)
		generated = password
	}
	if !validText(password, 12, 256) {
		return "", errors.New("ADMIN_PASSWORD must contain 12–256 characters")
	}
	hash, e := a.hash(ctx, password)
	if e != nil {
		return "", e
	}
	tx, e := a.Database.BeginTx(ctx, nil)
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	q := &request{Request: (&http.Request{}).WithContext(ctx), api: a, tx: tx}
	if e = q.lock("bootstrap_lock"); e != nil {
		return "", e
	}
	if e = q.row("select exists(select 1 from users)").Scan(&exists); e != nil || exists {
		return "", e
	}
	uid := uuid.NewString()
	t := now()
	_, e = q.exec("insert into users(id,username,password_hash,role,status,password_change_recommended,created_at,updated_at) values(?,'root',?,'ADMIN','ACTIVE',1,?,?)", uid, hash, t, t)
	if e != nil {
		return "", e
	}
	var templates []object
	if e = json.Unmarshal(templateData, &templates); e != nil {
		return "", e
	}
	for _, plan := range templates {
		id := field(plan, "id")
		delete(plan, "id")
		def, e := json.Marshal(plan)
		if e != nil {
			return "", e
		}
		if _, e = q.exec("insert into operation_plans(id,name,description,category,created_by,created_at,updated_at) values(?,?,?,?,?,?,?) on conflict(id) do nothing", id, plan["name"], plan["description"], plan["category"], uid, t, t); e != nil {
			return "", e
		}
		if _, e = q.exec("insert into operation_plan_versions(id,plan_id,version,schema_version,definition_json,created_by,created_at) values(?,?,1,2,?,?,?) on conflict(plan_id,version) do nothing", strings.Replace(id, "41000000", "42000000", 1), id, string(def), uid, t); e != nil {
			return "", e
		}
	}
	if e = q.audit("auth.bootstrap", "user", uid, nil); e != nil {
		return "", e
	}
	if e = tx.Commit(); e != nil {
		return "", e
	}
	return generated, nil
}
