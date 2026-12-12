package control

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var cursorFormat = regexp.MustCompile(`^([0-9]{1,16})\.([A-Za-z0-9_-]{1,128})$`)

func (a *API) auditRoutes(r chi.Router) {
	a.route(r, "GET", "audit", 200, signed, func(q *request) (any, error) {
		rs, e := q.rows(`select id,user_id as "actorId",actor_type as "actorType",action,resource_type as "resourceType",resource_id as "resourceId",details_json,created_at as "createdAt" from audit_logs order by created_at desc limit 200`)
		if e != nil {
			return nil, e
		}
		for _, v := range rs {
			var detail any
			if e = json.Unmarshal([]byte(field(v, "details_json")), &detail); e != nil {
				return nil, e
			}
			delete(v, "details_json")
			v["detail"] = auditDetail(detail)
		}
		return rs, nil
	})
	a.route(r, "GET", "audit/records", 200, signed, func(q *request) (any, error) {
		f := q.URL.Query()
		where := []string{"1=1"}
		args := []any{}
		cols := map[string]string{"action": "l.action", "resourceType": "l.resource_type", "resourceId": "l.resource_id", "actor": "u.username"}
		for k, v := range f {
			if len(v) != 1 || !validText(v[0], 0, 160) || !slices.Contains([]string{"action", "resourceType", "resourceId", "actor", "actorType", "from", "to", "limit", "cursor"}, k) {
				return nil, reject(400, "无效审计筛选")
			}
		}
		for _, k := range []string{"action", "resourceType", "resourceId", "actor"} {
			if value := strings.TrimSpace(f.Get(k)); value != "" {
				pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(value) + "%"
				s := "lower(" + cols[k] + ") like lower(?) escape '!'"
				args = append(args, pattern)
				if k == "actor" {
					s = "(" + s + " or lower(l.user_id) like lower(?) escape '!')"
					args = append(args, pattern)
				}
				where = append(where, s)
			}
		}
		if k := f.Get("actorType"); f.Has("actorType") {
			if k != "USER" && k != "SYSTEM" {
				return nil, reject(400, "无效审计主体")
			}
			where = append(where, "l.actor_type=?")
			args = append(args, k)
		}
		bounds := map[string]int64{}
		for _, k := range []string{"from", "to"} {
			if f.Has(k) {
				n, e := strconv.ParseInt(f.Get(k), 10, 64)
				if e != nil || n < 0 || n > 9007199254740991 {
					return nil, reject(400, "时间范围无效")
				}
				bounds[k] = n
				op := ">="
				if k == "to" {
					op = "<"
				}
				where = append(where, "l.created_at"+op+"?")
				args = append(args, n)
			}
		}
		if f.Has("from") && f.Has("to") && bounds["from"] >= bounds["to"] {
			return nil, reject(400, "结束时间必须晚于开始时间")
		}
		if f.Has("cursor") {
			m := cursorFormat.FindStringSubmatch(f.Get("cursor"))
			if m == nil {
				return nil, reject(400, "审计记录翻页位置无效")
			}
			n, e := strconv.ParseInt(m[1], 10, 64)
			if e != nil || n > 9007199254740991 {
				return nil, reject(400, "审计记录翻页位置无效")
			}
			where = append(where, "(l.created_at,l.id)<(?,?)")
			args = append(args, n, m[2])
		}
		limit := 50
		if f.Has("limit") {
			n, e := strconv.Atoi(f.Get("limit"))
			if e != nil || n < 1 || n > 200 {
				return nil, reject(400, "分页无效")
			}
			limit = n
		}
		sql := `select l.id,l.action,l.resource_type as "resourceType",l.resource_id as "resourceId",l.actor_type as "actorType",l.user_id as "actorId",u.username as "actorName",l.created_at as "createdAt" from audit_logs l left join users u on u.id=l.user_id where ` + strings.Join(where, " and ") + " order by l.created_at desc,l.id desc limit ?"
		rs, e := q.rows(sql, append(args, limit+1)...)
		if e != nil {
			return nil, e
		}
		var next any
		if len(rs) > limit {
			rs = rs[:limit]
			last := rs[limit-1]
			next = strconv.FormatInt(last["createdAt"].(int64), 10) + "." + field(last, "id")
		}
		return object{"items": rs, "nextCursor": next}, nil
	})
}
