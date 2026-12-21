package control

import (
	"database/sql"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"regexp"
	"slices"
)

const userCols = `id,username,role,status,must_change_password as "mustChangePassword",created_at as "createdAt",updated_at as "updatedAt"`

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,63}$`)

func validRole(s string) bool { return slices.Contains([]string{"VIEWER", "OPERATOR", "ADMIN"}, s) }
func listed(r object) object  { r["mustChangePassword"] = r["mustChangePassword"] == int64(1); return r }
func (q *request) userByID(id string) (object, error) {
	rows, e := q.rows("select "+userCols+" from users where id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "用户不存在")
	}
	return listed(rows[0]), nil
}
func (q *request) revoke(id string) error {
	_, e := q.exec("update auth_sessions set revoked_at=? where user_id=? and revoked_at is null", now(), id)
	return e
}
func (a *API) userRoutes(r chi.Router) {
	a.route(r, "GET", "users", 200, admin, func(q *request) (any, error) {
		items, e := q.rows("select " + userCols + ",case when exists(select 1 from system_settings rs where rs.key='access:user:'||users.id) then 1 else 0 end as restricted from users order by created_at,id")
		for _, u := range items {
			listed(u)
			if u["restricted"] == int64(1) {
				u["restricted"] = true
			} else {
				delete(u, "restricted")
			}
		}
		return items, e
	})
	a.passwordRoute(r, "users", 201, admin)
	a.passwordRoute(r, "users/{id}/reset-password", 200, admin)
	a.route(r, "PATCH", "users/{id}", 200, admin, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "id")
		if id == q.user.ID {
			return nil, reject(409, "不能修改当前账户的角色或状态")
		}
		o, e := q.body("role", "status")
		if e != nil {
			return nil, e
		}
		if len(o) == 0 {
			return nil, reject(400, "请提供角色或状态")
		}
		user, e := q.userByID(id)
		if e != nil {
			return nil, e
		}
		before := object{"role": user["role"], "status": user["status"]}
		for k := range o {
			v := field(o, k)
			if k == "role" && !validRole(v) || k == "status" && v != "ACTIVE" && v != "DISABLED" {
				return nil, reject(400, "无效角色或状态")
			}
			user[k] = v
		}
		if user["role"] == before["role"] && user["status"] == before["status"] {
			return user, nil
		}
		if before["role"] != user["role"] {
			if e := q.checkScopeRoleChange(id, field(user, "role")); e != nil {
				return nil, e
			}
		}
		if _, e = q.exec("update users set role=?,status=?,updated_at=? where id=?", user["role"], user["status"], now(), id); e != nil {
			return nil, e
		}
		if e = q.revoke(id); e != nil {
			return nil, e
		}
		if e = q.audit("user.update", "user", id, object{"before": before, "after": object{"role": user["role"], "status": user["status"]}}); e != nil {
			return nil, e
		}
		return q.userByID(id)
	})
}
func (a *API) passwordRoute(r chi.Router, path string, status int, p policy) {
	a.direct(r, "POST", path, status, p, func(q *request) (any, error) { return a.passwordWrite(q, path, p) })
}
func (a *API) passwordWrite(q *request, path string, p policy) (any, error) {
	keys := []string{"password"}
	if path == "users" {
		keys = append(keys, "username", "role", "restricted")
	} else if path == "auth/change-password" {
		keys = []string{"currentPassword", "newPassword"}
	}
	o, e := q.body(keys...)
	if e != nil {
		return nil, e
	}
	pw := field(o, "password")
	var old string
	switch path {
	case "users":
		if v, exists := o["restricted"]; exists {
			if flag, ok := v.(bool); !ok || flag && field(o, "role") == "ADMIN" {
				return nil, reject(400, "请为非管理员选择有效的授权范围")
			}
		}
		if !usernamePattern.MatchString(field(o, "username")) || !validRole(field(o, "role")) {
			return nil, reject(400, "无效用户名或角色")
		}
	case "auth/change-password":
		pw = field(o, "newPassword")
		current := field(o, "currentPassword")
		if !validText(current, 1, 256) {
			return nil, reject(400, "无效当前密码")
		}
		if pw == current {
			return nil, reject(400, "新密码不能与当前密码相同")
		}
		if e = q.row("select password_hash from users where id=? and status='ACTIVE'", q.user.ID).Scan(&old); e != nil {
			return nil, e
		}
		ok, e := a.matches(q.Context(), current, old)
		if e != nil {
			return nil, e
		}
		if !ok {
			if e = q.audit("auth.change_password_failed", "user", q.user.ID, nil); e != nil {
				return nil, e
			}
			return nil, reject(401, "当前密码错误")
		}
	default:
		if chi.URLParam(q.Request, "id") == q.user.ID {
			return nil, reject(409, "请在个人账户中修改自己的密码")
		}
	}
	if !validText(pw, 12, 256) {
		return nil, reject(400, "密码须为 12–256 个字符")
	}
	hash, e := a.hash(q.Context(), pw)
	if e != nil {
		return nil, e
	}
	return q.write(p, p == admin, func(q *request) (any, error) {
		if path == "users" {
			id := uuid.NewString()
			var created string
			e := q.row("insert into users(id,username,password_hash,must_change_password,role,status,created_at,updated_at) values(?,?,?,1,?,'ACTIVE',?,?) on conflict(username) do nothing returning id", id, o["username"], hash, o["role"], now(), now()).Scan(&created)
			if errors.Is(e, sql.ErrNoRows) {
				return nil, reject(409, "用户名已存在")
			}
			if e != nil {
				return nil, e
			}
			detail := object{"role": o["role"]}
			if o["restricted"] == true {
				scope := emptyResourceScope()
				scope.Restricted = true
				scope.Revision = uuid.NewString()
				if _, e = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?)", resourceUserPrefix+id, encode(scope), now()); e != nil {
					return nil, e
				}
				detail["restricted"] = true
			}
			if e = q.audit("user.create", "user", id, detail); e != nil {
				return nil, e
			}
			createdUser, e := q.userByID(id)
			if e == nil && o["restricted"] == true {
				createdUser["restricted"] = true
			}
			return createdUser, e
		}
		id := chi.URLParam(q.Request, "id")
		action := "user.reset_password"
		var changed string
		if path == "auth/change-password" {
			id = q.user.ID
			action = "auth.change_password"
			e = q.row("update users set password_hash=?,must_change_password=0,password_change_recommended=0,updated_at=? where id=? and password_hash=? returning id", hash, now(), id, old).Scan(&changed)
			if errors.Is(e, sql.ErrNoRows) {
				return nil, reject(409, "会话或密码已变化，请重新登录")
			}
		} else {
			e = q.row("update users set password_hash=?,must_change_password=1,password_change_recommended=0,updated_at=? where id=? returning id", hash, now(), id).Scan(&changed)
			if errors.Is(e, sql.ErrNoRows) {
				return nil, reject(404, "用户不存在")
			}
		}
		if e != nil {
			return nil, e
		}
		if e = q.revoke(id); e != nil {
			return nil, e
		}
		if e = q.audit(action, "user", id, nil); e != nil {
			return nil, e
		}
		if path == "auth/change-password" {
			q.clearCookie()
			return success(), nil
		}
		return q.userByID(id)
	})
}
