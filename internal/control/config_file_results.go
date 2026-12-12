package control

import (
	"database/sql"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// Project only the metadata the task page can display. The encrypted source
// and the frozen SSH credential revision never enter an HTTP response.
func (a *API) configFileResults(r chi.Router) {
	a.route(r, "GET", "config-files/tasks/{id}", 200, signed, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "id")
		if _, e := uuid.Parse(id); e != nil {
			return nil, reject(400, "无效任务 ID")
		}
		rows, e := q.db().QueryContext(q.Context(), q.bind(`select p.id,p.path,p.sensitive,p.validation,p.source_digest,p.encrypted_source is not null,
  t.status,t.created_by,coalesce(t.finished_at,0),x.server_id,x.server_name_snapshot,x.status,x.started_at is not null,
  c.restore_of is not null,c.result,c.restore_task_id,coalesce(r.status,'')
  from tasks t join config_file_changes c on c.task_id=t.id join task_targets x on x.task_id=c.task_id and x.server_id=c.server_id
  join config_file_previews p on p.id=c.preview_id left join tasks r on r.id=c.restore_task_id
  where t.id=? and t.task_type='CONFIG_FILE' and t.deleted_at is null order by x.server_name_snapshot,c.server_id`), id)
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		var body object
		targets := []object{}
		cutoff := time.Now().Add(-7 * 24 * time.Hour).UnixMilli()
		for rows.Next() {
			var preview, path, validation, digest, parent, owner, server, name, status, restoreStatus string
			var sensitive int
			var finished int64
			var source, started, restore bool
			var result, restoreID sql.NullString
			if e = rows.Scan(&preview, &path, &sensitive, &validation, &digest, &source, &parent, &owner, &finished, &server, &name, &status, &started, &restore, &result, &restoreID, &restoreStatus); e != nil {
				return nil, e
			}
			mode := "APPLY"
			if restore {
				mode = "RESTORE"
			}
			if body == nil {
				body = object{"taskId": id, "previewId": preview, "path": path, "sensitive": sensitive != 0, "validation": validation, "sourceDigest": digest, "mode": mode}
			}
			allowed := (q.user.Role == "ADMIN" || q.user.Role == "OPERATOR" && q.user.ID == owner) && !restore && terminalTask(parent) && (!restoreID.Valid || terminalTask(restoreStatus)) && restoreStatus != "SUCCESS"
			applied := result.String == "APPLIED" || result.String == "UNKNOWN" || !result.Valid && status == "NEEDS_ATTENTION" && started
			if result.Valid {
				status = result.String
			}
			var rid any
			if restoreID.Valid {
				rid = restoreID.String
			}
			targets = append(targets, object{"serverId": server, "name": name, "status": status, "canRestore": allowed && applied, "restored": restoreStatus == "SUCCESS", "restoreTaskId": rid, "canRetry": allowed && source && finished > cutoff && result.String != "APPLIED"})
		}
		if e = rows.Err(); e != nil {
			return nil, e
		}
		if body == nil {
			return nil, reject(404, "配置文件任务没有可用记录")
		}
		body["targets"] = targets
		return body, nil
	})
}
