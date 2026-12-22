package control

import (
	"slices"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
)

func (q *request) refreshServiceLogs() (any, error) {
	body, err := q.body("sourceIds")
	if err != nil {
		return nil, err
	}
	var ids []string
	if body["sourceIds"] != nil {
		values, ok := body["sourceIds"].([]any)
		if !ok || len(values) == 0 || len(values) > 100 {
			return nil, reject(400, "请选择有效的日志源")
		}
		for _, v := range values {
			id, ok := v.(string)
			if !ok || len(id) != 36 || uuid.Validate(id) != nil || slices.Contains(ids, id) {
				return nil, reject(400, "日志源编号无效或重复")
			}
			ids = append(ids, id)
		}
	}
	byHost := map[string][]object{}
	_, err = q.write(operator, false, func(q *request) (any, error) {
		monitor, project, err := q.logScope()
		if err != nil {
			return nil, err
		}
		sql := "select id,server_id,attempted_at,lease_until from service_log_sources where monitor_id=? and enabled=1"
		args := []any{monitor}
		if project != "" {
			sql += " and project_id=?"
			args = append(args, project)
		}
		rows, err := q.rows(sql+" order by server_id,id", args...)
		if err != nil {
			return nil, err
		}
		selected := []string{}
		at := now()
		for _, row := range rows {
			id := field(row, "id")
			if ids != nil && !slices.Contains(ids, id) {
				continue
			}
			selected = append(selected, id)
			host := field(row, "server_id")
			row["inFlight"] = row["lease_until"].(int64) > at
			byHost[host] = append(byHost[host], row)
			if _, err = q.exec("update service_log_sources set next_at=? where id=?", at, id); err != nil {
				return nil, err
			}
		}
		if ids != nil && len(selected) != len(ids) {
			return nil, reject(400, "只能刷新此服务已启用的日志源")
		}
		kind := "service_monitor"
		var projectID any
		if project != "" {
			kind = "service"
			projectID = project
		}
		return nil, q.audit("service.logs.refresh", kind, monitor, object{"projectId": projectID, "sourceIds": selected})
	})
	if err != nil {
		return nil, err
	}
	var jobs errgroup.Group
	jobs.SetLimit(3)
	for _, targets := range byHost {
		jobs.Go(func() error {
			req := q.api.recoveryRequest(q.Context())
			for _, t := range targets {
				if err := req.refreshLogTarget(t); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err = jobs.Wait(); err != nil {
		return nil, err
	}
	if err = q.authorize(operator, false); err != nil {
		return nil, err
	}
	return q.serviceLogSources()
}

func (q *request) refreshLogTarget(target object) error {
	for {
		var claim *logSource
		wait := false
		_, err := q.jobTransaction(func() (any, error) {
			if err := q.lock("go:service-log-claims"); err != nil {
				return nil, err
			}
			rows, err := q.rows(q.sourceQuery()+" and l.id=? and l.server_id=?", target["id"], target["server_id"])
			if err != nil || len(rows) == 0 {
				return nil, err
			}
			row := rows[0]
			at := now()
			if row["lease_until"].(int64) > at {
				wait = true
				return nil, nil
			}
			if target["inFlight"] == true || row["attempted_at"] != target["attempted_at"] {
				return nil, nil
			}
			var occupied, hostBusy int
			if err = q.row("select count(*),count(case when server_id=? then 1 end) from service_log_sources where lease_until>?", target["server_id"], at).Scan(&occupied, &hostBusy); err != nil {
				return nil, err
			}
			// Two background slots plus one manual slot, with one reader per host.
			if occupied >= 3 || hostBusy > 0 {
				wait = true
				return nil, nil
			}
			claim, err = q.leaseLogSource(row, at)
			return nil, err
		})
		if err != nil {
			return err
		}
		if claim != nil {
			return q.api.collectClaimedLog(q.Context(), *claim)
		}
		if !wait {
			return nil
		}
		select {
		case <-q.Context().Done():
			return q.Context().Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}
