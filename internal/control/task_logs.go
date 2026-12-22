package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/Yui100901/veyops/internal/tasklog"
	"github.com/go-chi/chi/v5"
)

func logOffset(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	v, e := strconv.ParseUint(s, 10, 53)
	if e != nil {
		return 0, reject(400, "日志offset必须为非负整数")
	}
	return int64(v), nil
}
func readTaskLog(q *request, offset int64) (tasklog.Chunk, string, error) {
	return taskLogFor(q, chi.URLParam(q.Request, "id"), chi.URLParam(q.Request, "targetId"), offset)
}

func taskLogFor(q *request, id, target string, offset int64) (tasklog.Chunk, string, error) {
	var key, server, status string
	query := "select coalesce(log_file_key,''),status,'' from tasks where id=? and deleted_at is null"
	args := []any{id}
	if target != "" {
		query = `select case when x.server_id is null then '' else coalesce(t.log_file_key,'') end,t.status,coalesce(x.server_id,'') from tasks t join task_targets x on x.task_id=t.id where t.id=? and t.deleted_at is null and x.id=?`
		args = append(args, target)
	}
	e := q.row(query, args...).Scan(&key, &status, &server)
	if errors.Is(e, sql.ErrNoRows) {
		e = reject(404, "任务或目标不存在")
	}
	if e != nil {
		return tasklog.Chunk{}, "", e
	}
	if terminalTask(status) {
		var cleaned bool
		if e = q.row("select exists(select 1 from system_settings where key=?)", prunedTaskLog+id).Scan(&cleaned); e != nil {
			return tasklog.Chunk{}, "", e
		}
		if cleaned {
			const notice = "任务日志已按保留策略清理。"
			chunk := tasklog.Chunk{Cleaned: true, Next: int64(len(notice))}
			if offset == 0 {
				chunk.Content = notice
			}
			return chunk, status, nil
		}
	}
	chunk, e := tasklog.Read(taskLogDir(), key, server, offset, terminalTask(status))
	return chunk, status, e
}

func taskLogDir() string {
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		dir = "data"
	}
	return dir
}
func (a *API) taskLogs(r chi.Router) {
	get := func(q *request) (any, error) {
		v, e := logOffset(q.URL.Query().Get("offset"))
		if e != nil {
			return nil, e
		}
		chunk, _, e := readTaskLog(q, v)
		return chunk, e
	}
	a.route(r, "GET", "tasks/{id}/logs", 200, signed, get)
	a.route(r, "GET", "tasks/{id}/targets/{targetId}/logs", 200, signed, get)
	r.Get(prefix+"tasks/{id}/logs/stream", func(w http.ResponseWriter, h *http.Request) {
		q := &request{Request: h, api: a}
		if cookie, e := h.Cookie("veyops_session"); e == nil {
			q.token = cookie.Value
		}
		raw := h.Header.Get("Last-Event-ID")
		if raw == "" {
			raw = h.URL.Query().Get("offset")
		}
		first := true
		offset, offsetErr := logOffset(raw)
		timer := time.NewTicker(time.Second)
		defer timer.Stop()
		rc := http.NewResponseController(w)
		for {
			e := q.authorize(signed, false)
			if e == nil {
				e = offsetErr
			}
			var chunk tasklog.Chunk
			var status string
			if e == nil {
				chunk, status, e = readTaskLog(q, offset)
			}
			if e != nil {
				if first {
					p := &problem{}
					if !errors.As(e, &p) {
						p = &problem{status: 500, message: "读取任务日志失败"}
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
			offset = chunk.Next
			complete := chunk.Content == "" && terminalTask(status)
			data, _ := json.Marshal(object{"content": chunk.Content, "nextOffset": offset, "status": status, "complete": complete, "cleaned": chunk.Cleaned})
			_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_, e = fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", offset, data)
			if e != nil || rc.Flush() != nil || complete {
				return
			}
			_ = rc.SetWriteDeadline(time.Time{})
			if chunk.Content != "" {
				continue
			}
			select {
			case <-h.Context().Done():
				return
			case <-timer.C:
			}
		}
	})
}
func terminalTask(status string) bool {
	switch status {
	case "SUCCESS", "FAILED", "PARTIAL_FAILED", "CANCELLED", "TIMED_OUT", "NEEDS_ATTENTION":
		return true
	}
	return false
}
