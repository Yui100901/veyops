package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) commandInput(r chi.Router) {
	a.route(r, "POST", "commands/{taskId}/input", 201, operator, func(q *request) (any, error) {
		body, e := q.body("input", "targetIds")
		if e != nil {
			return nil, e
		}
		line, ok := body["input"].(string)
		if !ok || utf8.RuneCountInString(line) > 4096 {
			return nil, reject(400, "无效交互输入")
		}
		line = strings.ReplaceAll(line, "\r\n", "\n")
		if line == "" || strings.ContainsFunc(line, func(r rune) bool { return r < 32 && r != '\t' && r != '\n' || r == 127 }) {
			return nil, reject(400, "交互输入只接受文本和换行")
		}
		for part := range strings.SplitSeq(line, "\n") {
			if len(part) > 4095 {
				return nil, reject(400, "交互输入每行不能超过 4095 字节")
			}
		}
		if !strings.HasSuffix(line, "\n") {
			line += "\n"
		}
		var requested []string
		if raw := body["targetIds"]; raw != nil {
			records, ok := raw.([]any)
			if !ok || len(records) == 0 || len(records) > 100 {
				return nil, reject(400, "请选择接收输入的目标")
			}
			seen := map[string]bool{}
			for _, v := range records {
				id, ok := v.(string)
				if !ok {
					return nil, reject(400, "无效目标")
				}
				if !seen[id] {
					seen[id] = true
					requested = append(requested, id)
				}
			}
		}
		id := chi.URLParam(q.Request, "taskId")
		var status, kind, owner, payload string
		e = q.row("update tasks set updated_at=updated_at where id=? and deleted_at is null returning status,task_type,created_by,payload_json", id).Scan(&status, &kind, &owner, &payload)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "任务不存在")
		}
		if e != nil {
			return nil, e
		}
		if q.user.Role != "ADMIN" && q.user.ID != owner {
			return nil, reject(403, "仅任务执行者或管理员可以发送交互输入")
		}
		var p struct{ Interactive bool }
		if e = json.Unmarshal([]byte(payload), &p); e != nil {
			return nil, e
		}
		if kind != "COMMAND" || !p.Interactive {
			return nil, reject(400, "该任务不接收交互输入")
		}
		if status != "RUNNING" {
			return nil, reject(409, "交互任务尚未启动或已结束")
		}
		query := "select id from task_targets where task_id=? and status='RUNNING'"
		args := []any{id}
		if len(requested) > 0 {
			query += " and id in(" + q.listParam() + ")"
			args = append(args, encode(requested))
		}
		rows, e := q.rows(query, args...)
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 || len(requested) > 0 && len(rows) != len(requested) {
			return nil, reject(409, "部分目标尚未启动或已断开")
		}
		current := now()
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			target := row["id"].(string)
			ids = append(ids, target)
			if _, e = q.exec("delete from interactive_command_inputs where task_target_id=? and created_at<?", target, current-120000); e != nil {
				return nil, e
			}
			var n int
			var last int64
			if e = q.row("select count(*),coalesce(max(sequence),0) from interactive_command_inputs where task_target_id=?", target).Scan(&n, &last); e != nil {
				return nil, e
			}
			if n >= 16 {
				return nil, reject(409, "交互输入处理较慢，请稍后再发送")
			}
			encrypted, e := a.Vault.SealBound(target, line)
			if e != nil {
				return nil, e
			}
			if _, e = q.exec("insert into interactive_command_inputs(id,task_target_id,sequence,created_at,encrypted_input) values(?,?,?,?,?)", uuid.NewString(), target, max(current, last+1), current, encrypted); e != nil {
				return nil, e
			}
		}
		return object{"targetIds": ids}, nil
	})
}
