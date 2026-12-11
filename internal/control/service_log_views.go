package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const logRetentionDays = 7

var serviceLogCursor = regexp.MustCompile("^([0-9]{1,16})[.]([a-f0-9]{64})$")

func (q *request) logScope() (string, string, error) {
	service, e := resourceParam(q, "service")
	if e != nil {
		return "", "", e
	}
	project := chi.URLParam(q.Request, "project")
	sql := "select exists(select 1 from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and p.deleted_at is null"
	args := []any{service}
	if project != "" {
		if _, e = resourceParam(q, "project"); e != nil {
			return "", "", e
		}
		sql += " and p.id=?)"
		args = append(args, project)
	} else {
		sql += ") or exists(select 1 from service_monitors m left join services s on s.id=m.service_id left join projects p on p.id=m.project_id where m.id=? and s.archived_at is null and p.deleted_at is null)"
		args = append(args, service)
	}
	var ok bool
	if e = q.row(sql, args...).Scan(&ok); e != nil {
		return "", "", e
	}
	if !ok {
		return "", "", reject(404, "服务不存在或已归档")
	}
	return service, project, nil
}
func logNumber(s string, min, max int64) (int64, error) {
	n, e := strconv.ParseInt(s, 10, 64)
	if e != nil || n < min || n > max {
		return 0, reject(400, "日志查询参数无效")
	}
	return n, nil
}
func (q *request) logWindow(stream bool) (object, error) {
	service, project, e := q.logScope()
	if e != nil {
		return nil, e
	}
	return q.logEntries(service, project, stream)
}

func (q *request) logEntries(service, project string, stream bool) (object, error) {
	var e error
	query := `select log.id,source.project_id as "projectId",source.service_id as "serviceId",source.id as "sourceId",source.monitor_id as "monitorId",h.id as "serverId",h.name as "serverName",source.type,log.instance_id as instance,log.instance_name as "instanceName",log.at,log.stream,log.message from service_log_entries log join service_log_sources source on source.id=log.source_id join servers h on h.id=source.server_id where source.monitor_id=?`
	args := []any{service}
	if project != "" {
		query += " and source.project_id=?"
		args = append(args, project)
	}
	params := q.URL.Query()
	from := int64(0)
	to := int64(9007199254740991)
	if params.Has("from") {
		from, e = logNumber(params.Get("from"), 0, to)
		if e != nil {
			return nil, e
		}
	}
	if params.Has("to") {
		to, e = logNumber(params.Get("to"), from, to)
		if e != nil {
			return nil, e
		}
	}
	args = append(args, max(from, now()-logRetentionDays*86400000), to)
	query += " and log.at>=? and log.at<=?"
	for _, filter := range []struct{ key, column string }{{"serverId", "h.id"}, {"sourceId", "source.id"}} {
		if id := params.Get(filter.key); params.Has(filter.key) {
			if _, e = uuid.Parse(id); e != nil || len(id) != 36 {
				return nil, reject(400, "无效的日志资源标识")
			}
			query += " and " + filter.column + "=?"
			args = append(args, id)
		}
	}
	if v := params.Get("instance"); v != "" {
		if utf8.RuneCountInString(v) > 180 {
			return nil, reject(400, "日志实例过长")
		}
		query += " and log.instance_id=?"
		args = append(args, v)
	}
	if raw := params.Get("q"); raw != "" {
		if utf8.RuneCountInString(raw) > 200 {
			return nil, reject(400, "关键词过长")
		}
		if v := strings.TrimSpace(raw); v != "" {
			query += " and lower(log.message) like lower(?) escape '!'"
			args = append(args, "%"+strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(v)+"%")
		}
	}
	if raw := params.Get("before"); raw != "" {
		pos := serviceLogCursor.FindStringSubmatch(raw)
		if len(pos) == 0 {
			return nil, reject(400, "日志翻页游标无效")
		}
		at, e := logNumber(pos[1], 0, 9007199254740991)
		if e != nil {
			return nil, e
		}
		query += " and (log.at<? or (log.at=? and log.id<?))"
		args = append(args, at, at, pos[2])
	}
	limit := int64(100)
	if stream {
		limit = 50
	}
	if params.Has("limit") {
		limit, e = logNumber(params.Get("limit"), 1, 200)
		if e != nil {
			return nil, e
		}
	}
	rows, e := q.rows(query+" order by log.at desc,log.id desc limit ?", append(args, limit+1)...)
	if e != nil {
		return nil, e
	}
	var cursor any
	if int64(len(rows)) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		cursor = fmt.Sprintf("%v.%s", last["at"], last["id"])
	}
	return object{"items": rows, "nextCursor": cursor}, nil
}
func (q *request) serviceLogSources() (any, error) {
	service, project, err := q.logScope()
	if err != nil {
		return nil, err
	}
	query := `select l.id,l.server_id as "serverId",h.name as "serverName",l.type,l.selector_json,
 l.removed_at,l.enabled,l.attempted_at as "lastAttemptAt",l.succeeded_at as "lastSuccessAt",l.error,
 case when l.enabled=0 then 'DISABLED' when l.lease_until>? then 'COLLECTING'
 when coalesce(l.error,'')<>'' then 'ERROR' when coalesce(l.succeeded_at,0)<>0 then 'OK' else 'PENDING' end as status
 from service_log_sources l join servers h on h.id=l.server_id where l.monitor_id=?`
	args := []any{now(), service}
	if project != "" {
		query += " and l.project_id=?"
		args = append(args, project)
	}
	rows, err := q.rows(query+" order by h.name,l.type,l.id", args...)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		selector, err := parseObject(row["selector_json"])
		if err != nil {
			return nil, err
		}
		row["selector"], row["removed"], row["enabled"] = selector, row["removed_at"] != nil, row["status"] != "DISABLED"
		delete(row, "removed_at")
		delete(row, "selector_json")
	}
	return object{"items": rows, "retentionDays": logRetentionDays, "maxEntriesPerSource": maxEntriesPerLogSource}, nil
}
func (a *API) logViews(r chi.Router) {
	for _, path := range []string{"projects/{project}/services/{service}/logs", "service-monitors/{service}/logs"} {
		a.direct(r, "POST", path+"/refresh", 201, operator, (*request).refreshServiceLogs)
		a.route(r, "GET", path+"/sources", 200, signed, (*request).serviceLogSources)
		a.route(r, "GET", path+"/entries", 200, signed, func(q *request) (any, error) { return q.logWindow(false) })
		r.Get(prefix+path+"/stream", a.serviceLogStream)
	}
}
func (a *API) serviceLogStream(w http.ResponseWriter, h *http.Request) {
	q := &request{Request: h, api: a}
	if c, e := h.Cookie("veyops_session"); e == nil {
		q.token = c.Value
	}
	rc := http.NewResponseController(w)
	const interval = 2 * time.Second
	tick := time.NewTicker(interval)
	defer tick.Stop()
	previous := ""
	first := true
	var window *liveLogWindow
	for {
		e := q.authorize(signed, false)
		var data, service, project string
		if e == nil {
			service, project, e = q.logScope()
		}
		if e == nil {
			if window == nil {
				var unsubscribe func()
				window, unsubscribe = a.logWindows.subscribe(h.URL.Path + "?" + h.URL.Query().Encode())
				defer unsubscribe()
			}
			data, e = window.read(time.Now(), interval, func() (object, error) { return q.logEntries(service, project, true) })
		}
		if e != nil {
			if first {
				p := &problem{}
				if !errors.As(e, &p) {
					p = &problem{status: 500, message: "读取服务日志失败"}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(p.status)
				_ = json.NewEncoder(w).Encode(object{"error": object{"code": fmt.Sprintf("HTTP_%d", p.status), "message": p.message}})
			}
			return
		}
		if first {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Accel-Buffering", "no")
			first = false
		}
		frame := "data: " + data + "\n\n"
		if data == previous {
			frame = "event: heartbeat\ndata: {}\n\n"
		}
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, e = fmt.Fprint(w, frame); e != nil || rc.Flush() != nil {
			return
		}
		_ = rc.SetWriteDeadline(time.Time{})
		previous = data
		select {
		case <-h.Context().Done():
			return
		case <-tick.C:
		}
	}
}
