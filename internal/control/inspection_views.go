package control

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"strconv"
)

func resourceParam(q *request, key string) (string, error) {
	s := chi.URLParam(q.Request, key)
	if _, e := uuid.Parse(s); len(s) != 36 || e != nil {
		return "", reject(400, "资源标识无效")
	}
	return s, nil
}
func (a *API) inspectionViews(r chi.Router) {
	a.route(r, "GET", "configuration-inspections/baselines", 200, signed, func(q *request) (any, error) {
		rows, e := q.rows("select b.baseline_json,g.name from configuration_baselines b join server_groups g on g.id=b.group_id where b.current_version=1 order by g.name,g.id")
		if e != nil {
			return nil, e
		}
		baselines := []object{}
		for _, r := range rows {
			v, e := parseObject(r["baseline_json"])
			if e != nil {
				return nil, e
			}
			v["groupName"] = r["name"]
			baselines = append(baselines, v)
		}
		return baselines, nil
	})
	a.route(r, "GET", "configuration-inspections", 200, signed, func(q *request) (any, error) {
		v := q.URL.Query()
		page := 1
		if v.Has("page") {
			n, e := strconv.Atoi(v.Get("page"))
			if e != nil || n < 1 || n > 1000000 {
				return nil, reject(400, "页码无效")
			}
			page = n
		}
		where := ""
		var args []any
		if v.Has("groupId") {
			id := v.Get("groupId")
			if _, e := uuid.Parse(id); e != nil || len(id) != 36 {
				return nil, reject(400, "分组标识无效")
			}
			where = " where group_id=?"
			args = append(args, id)
		}
		var total int
		if e := q.row("select count(*) from configuration_inspections"+where, args...).Scan(&total); e != nil {
			return nil, e
		}
		rows, e := q.rows("select summary_json from configuration_inspections"+where+" order by created_at desc,id desc limit 20 offset ?", append(args, (page-1)*20)...)
		if e != nil {
			return nil, e
		}
		summaries := []object{}
		for _, r := range rows {
			v, e := parseObject(r["summary_json"])
			if e != nil {
				return nil, e
			}
			summaries = append(summaries, v)
		}
		return object{"page": page, "pageSize": 20, "total": total, "items": summaries}, nil
	})
	a.route(r, "GET", "configuration-inspections/{id}", 200, signed, func(q *request) (any, error) {
		id, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		rows, e := q.rows("select report_json from configuration_inspections where id=?", id)
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 {
			return nil, reject(404, "配置盘点不存在")
		}
		return parseObject(rows[0]["report_json"])
	})
}
func (a *API) snapshotViews(r chi.Router) {
	const fields = `id,server_name as "serverName",started_at as "startedAt",finished_at as "finishedAt",status`
	present := func(r object) {
		if r["status"] == "RUNNING" && now()-r["startedAt"].(int64) >= 30000 {
			r["status"] = "INTERRUPTED"
		}
	}
	a.route(r, "GET", "monitoring/servers/{host}/snapshots", 200, signed, func(q *request) (any, error) {
		h, e := resourceParam(q, "host")
		if e != nil {
			return nil, e
		}
		if e = q.resourceExists("SERVER", h, false); e != nil {
			return nil, e
		}
		rows, e := q.rows("select "+fields+" from incident_snapshots where server_id=? order by started_at desc,id limit 20", h)
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			present(r)
		}
		return rows, nil
	})
	a.route(r, "GET", "monitoring/servers/{host}/snapshots/{id}", 200, signed, func(q *request) (any, error) {
		h, e := resourceParam(q, "host")
		if e != nil {
			return nil, e
		}
		id, e := resourceParam(q, "id")
		if e != nil {
			return nil, e
		}
		rows, e := q.rows("select "+fields+",data_json from incident_snapshots where server_id=? and id=?", h, id)
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 {
			return nil, reject(404, "现场快照不存在")
		}
		v := rows[0]
		present(v)
		var data any
		if raw := field(v, "data_json"); raw != "" {
			if e = json.Unmarshal([]byte(raw), &data); e != nil {
				return nil, e
			}
		}
		delete(v, "data_json")
		v["data"] = data
		return v, nil
	})
}
