package control

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

const logGrant = permitPath + "/logs"
const logNode = "nodes/{id}/logs"
const logMonitor = "service-monitors/{monitorId}/logs/observations"

func (a *API) resourceLogRoutes(r chi.Router) {
	a.route(r, "POST", logNode, 200, public, func(q *request) (any, error) {
		return q.jobTransaction(func() (any, error) {
			m, o, e := q.directObservation(chi.URLParam(q.Request, "id"), "LOG", "level", "message")
			if e != nil {
				return nil, e
			}
			return q.deviceLog(m, o, strings.TrimPrefix(q.Header.Get("Authorization"), "Bearer "))
		})
	})
	for _, path := range []string{logGrant, logNode, logMonitor} {
		a.direct(r, "GET", path, 200, signed, signedSnapshot((*request).resourceLogs))
		if path == logGrant {
			continue
		}
		base := path + "/rules"
		a.route(r, "GET", base, 200, admin, readSnapshot(admin, (*request).resourceLogRule))
		a.route(r, "POST", base+"/preview", 200, admin, (*request).resourceLogRule)
		a.route(r, "POST", base, 201, admin, (*request).resourceLogRule)
		a.route(r, "POST", base+"/{rule}/replay", 200, admin, (*request).resourceLogRule)
		a.route(r, "DELETE", base+"/{rule}", 200, admin, (*request).resourceLogRule)
	}
}
func (q *request) logRef() (resourceRef, error) {
	id, monitor := chi.URLParam(q.Request, "id"), chi.URLParam(q.Request, "monitorId")
	if q.user.Restricted {
		return resourceRef{}, grantDenied()
	}
	ref := newResourceRef("NODE", id)
	var n int
	var e error
	switch {
	case id != "":
		e = q.row("select count(*) from nodes where id=? and server_id is null and state<>'REMOVED'", id).Scan(&n)
	case monitor != "":
		ref = newResourceRef("MONITOR", monitor)
		e = q.row(`select count(*) from service_monitors m left join projects p on p.id=m.project_id left join services s on s.id=m.service_id
   where m.id=? and s.archived_at is null and p.deleted_at is null`, monitor).Scan(&n)
	default:
		return ref, grantDenied()
	}
	if e != nil {
		return ref, e
	}
	if n != 1 || !q.api.Plan.Has(ref.Module) {
		return ref, reject(404, "日志来源不可用")
	}
	return ref, nil
}

type logMarker struct {
	Scope    string `json:"scope"`
	Position int64  `json:"position"`
}

func (q *request) resourceLogs() (any, error) {
	p := q.URL.Query()
	limit, e := nodePageNumber(p.Get("limit"), 60, 200)
	if e != nil {
		return nil, e
	}
	grant := chi.URLParam(q.Request, "grantId")
	var ref resourceRef
	var args []any
	where := "l.source_kind=? and l.source_id=?"
	if grant != "" {
		g, err := q.grantFor(chi.URLParam(q.Request, "projectId"), grant, q.user.ID, "LOG")
		if err != nil || len(g.Targets) == 0 {
			return nil, grantDenied()
		}
		id := p.Get("nodeId")
		if id == "" && len(g.Targets) == 1 {
			id = g.Targets[0]
		}
		if !slices.Contains(g.Targets, id) {
			return nil, grantDenied()
		}
		ref = newResourceRef("NODE", id)
		where += " and l.capability_id=? and l.capability_version=?"
		args = append(args, g.Capability.ID, g.Capability.Version)
	} else {
		ref, e = q.logRef()
		if e != nil {
			return nil, e
		}
	}
	args = append([]any{ref.Kind, ref.ID}, args...)
	if s := p.Get("level"); s != "" {
		if !validLogLevel(s) {
			return nil, reject(400, "未知日志级别")
		}
		where += " and l.level=?"
		args = append(args, s)
	}
	if s := p.Get("logId"); s != "" {
		where += " and l.id=?"
		args = append(args, s)
	}
	if s := p.Get("q"); s != "" {
		if len(s) > 128 {
			return nil, reject(400, "查询文本过长")
		}
		query := "instr(lower(coalesce(s.message,l.message)),lower(?))>0"
		if q.api.Database.Dialect == "postgres" {
			query = "strpos(lower(coalesce(s.message,l.message)),lower(?))>0"
		}
		where += " and " + query
		args = append(args, s)
	}
	scope := tokenHash(encode([]any{q.user.ID, grant, where, args}))
	marker := func(n int64) string { return base64.RawURLEncoding.EncodeToString([]byte(encode(logMarker{scope, n}))) }
	after, before := p.Get("after"), p.Get("before")
	dir := "desc"
	var position int64
	if after != "" || before != "" {
		b, err := base64.RawURLEncoding.DecodeString(after + before)
		var c logMarker
		if err != nil || after != "" && before != "" || len(b) > 256 || json.Unmarshal(b, &c) != nil || c.Scope != scope || c.Position < 0 {
			return nil, reject(400, "日志游标无效，请重新查询")
		}
		if after != "" {
			dir = "asc"
			where += " and l.ordinal>?"
			position = c.Position
		} else {
			where += " and l.ordinal<?"
		}
		args = append(args, c.Position)
	}
	rows, e := q.rows(`select l.id,l.ordinal,l.protocol,l.level,l.observed_at as "observedAt",l.received_at as "receivedAt",l.live,l.diagnostic,l.location_id as "locationId",
  l.capability_id as "capabilityId",l.capability_version as version,coalesce(s.message,l.message) as message from resource_log_entries l
  left join service_log_entries s on s.id=l.service_entry_id where `+where+" order by l.ordinal "+dir+" limit ?", append(args, limit+1)...)
	if e != nil {
		return nil, e
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	if after != "" {
		slices.Reverse(rows)
	}
	result := object{"items": rows, "retentionDays": logRetentionDays, "maxEntries": maxEntriesPerLogSource, "hasMore": more}
	if len(rows) > 0 {
		position = rows[0]["ordinal"].(int64)
		if more && after == "" {
			result["before"] = marker(rows[len(rows)-1]["ordinal"].(int64))
		}
	}
	result["after"] = marker(position)
	ids := []string{}
	byID := map[string]object{}
	for _, r := range rows {
		id := field(r, "id")
		ids = append(ids, id)
		byID[id] = r
		delete(r, "ordinal")
		r["live"] = r["live"] == int64(1)
		r["message"], _ = safeLogText(field(r, "message"), "")
		r["matches"] = []object{}
	}
	if len(ids) > 0 && grant == "" {
		matches, err := q.rows(`select log_id,rule_id as "ruleId",rule_version as version,result_id as "resultId",status,reason,live from resource_log_matches
  where log_id in (`+q.listParam()+") order by rule_id,rule_version", encode(ids))
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			row := byID[field(m, "log_id")]
			delete(m, "log_id")
			m["live"] = m["live"] == int64(1)
			row["matches"] = append(row["matches"].([]object), m)
		}
	}
	return result, nil
}
