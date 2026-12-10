package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/schedule"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func scheduleZone() string {
	if zone := os.Getenv("TZ"); zone != "" {
		return zone
	}
	return "UTC"
}

func scheduleTiming(input object) (schedule.Timing, object, error) {
	var t schedule.Timing
	if !known(input, "type", "timeZone", "runAt", "intervalSeconds", "cron") || json.Unmarshal([]byte(encode(input)), &t) != nil {
		return t, nil, reject(400, "计划时间配置无效")
	}
	if input["timeZone"] == nil {
		t.TimeZone = scheduleZone()
	}
	if _, err := time.LoadLocation(t.TimeZone); err != nil || t.TimeZone == "" || t.TimeZone == "Local" {
		return t, nil, reject(400, "请填写有效的 IANA 时区")
	}
	out := object{"type": t.Type, "timeZone": t.TimeZone}
	switch t.Type {
	case "ONCE":
		out["runAt"] = t.RunAt
	case "INTERVAL":
		out["intervalSeconds"] = t.IntervalSeconds
	case "CRON":
		t.Cron = strings.Join(strings.Fields(strings.ToUpper(t.Cron)), " ")
		out["cron"] = t.Cron
	}
	return t, out, nil
}

func (a *API) scheduleEditRoutes(r chi.Router) {
	a.route(r, "GET", "operation-schedules/time-zone", 200, signed, func(q *request) (any, error) { return object{"timeZone": scheduleZone()}, nil })
	for _, route := range []struct {
		method, path, action string
		status               int
	}{
		{"POST", "/preview", "preview", 201}, {"POST", "/{id}/preview", "preview", 201}, {"POST", "", "save", 201}, {"PATCH", "/{id}", "save", 200}, {"POST", "/{id}/enable", "enable", 201},
	} {
		a.direct(r, route.method, "operation-schedules"+route.path, route.status, operator, func(q *request) (any, error) { return q.editSchedule(route.action) })
	}
}

func (q *request) editSchedule(action string) (any, error) {
	keys := []string{"name", "kind", "sourceId", "sourceVersion", "timing", "target", "parameters", "strategy", "maxParallel", "failurePolicy", "timeoutSeconds", "requireConfirmation"}
	switch action {
	case "save":
		keys = append(keys, "enabled", "expectedConfigurationHash")
	case "enable":
		keys = []string{"expectedConfigurationHash"}
	}
	input, err := q.body(keys...)
	if err != nil {
		return nil, err
	}
	expected := field(input, "expectedConfigurationHash")
	enabled, ok := input["enabled"].(bool)
	if action != "preview" && (!targetDigest.MatchString(expected) || action == "save" && !ok) {
		return nil, reject(400, "保存参数无效")
	}
	id := chi.URLParam(q.Request, "id")
	owner := q.user.ID
	var existing object
	if id != "" {
		if _, err = resourceParam(q, "id"); err != nil {
			return nil, err
		}
		rows, e := q.rows("select * from operation_schedules where id=? and status<>'DELETED' and (owner_id=? or ?='ADMIN')", id, owner, q.user.Role)
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 {
			return nil, reject(404, "定时运维计划不存在")
		}
		existing = rows[0]
		owner = field(existing, "owner_id")
		if action == "enable" {
			enabled = true
			input, err = parseObject(existing["config_json"])
			if err != nil {
				return nil, err
			}
			input["name"], input["kind"], input["sourceId"], input["sourceVersion"] = existing["name"], existing["kind"], existing["source_id"], float64(existing["source_version"].(int64))
		}
	}
	name := strings.TrimSpace(field(input, "name"))
	source := field(input, "sourceId")
	version := input["sourceVersion"]
	if _, e := uuid.Parse(source); e != nil || input["kind"] != "OPERATION_PLAN" || !validText(name, 1, 120) || !inRange(version, 1, 2147483647, true) {
		return nil, reject(400, "计划名称或来源版本无效")
	}
	v, err := q.planVersion(source, version)
	if err != nil {
		return nil, err
	}
	var compiled object
	if at(v["definition"], "canvas") != nil {
		compiled, err = q.compileCanvasSchedule(id, input)
		if err != nil {
			return nil, err
		}
	}
	return q.write(operator, false, func(q *request) (any, error) {
		if existing != nil {
			var current string
			err := q.row("update operation_schedules set revision=revision where id=? and revision=? and status<>'DELETED' and (owner_id=? or ?='ADMIN') returning id", id, existing["revision"], q.user.ID, q.user.Role).Scan(&current)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, reject(409, "计划已变化，请重新预览")
			}
			if err != nil {
				return nil, err
			}
		}
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		locked, err := q.planVersion(source, version)
		if err != nil {
			return nil, err
		}
		if locked["id"] != v["id"] || locked["definition_json"] != v["definition_json"] {
			return nil, reject(409, "方案版本已变化")
		}
		t, clock, err := scheduleTiming(obj(input["timing"]))
		if err != nil {
			return nil, err
		}
		at := now()
		cursor := at
		upcoming := []int64{}
		for range 5 {
			next, e := t.Next(at, cursor)
			if e != nil {
				return nil, reject(400, e.Error())
			}
			if next == 0 {
				break
			}
			upcoming = append(upcoming, next)
			cursor = next
		}
		var next any
		if len(upcoming) > 0 {
			next = upcoming[0]
		}
		target := obj(input["target"])
		if !known(target, "serverIds", "groupIds", "savedTargetId") {
			return nil, reject(400, "计划目标选择无效")
		}
		for _, k := range []string{"serverIds", "groupIds"} {
			if target[k] == nil {
				target[k] = []any{}
			}
			ids, e := targetStrings(target[k], false)
			if e != nil {
				return nil, e
			}
			if len(ids) != len(items(target[k])) {
				return nil, reject(400, "计划目标重复")
			}
		}
		sel, err := parseTargetSelection(target)
		if err != nil {
			return nil, err
		}
		targets, rule, err := q.resolveSelection(sel)
		if err != nil {
			return nil, err
		}
		view, err := targetPreview(targets, rule)
		if err != nil {
			return nil, err
		}
		if existing != nil && rule != nil {
			old, e := parseObject(existing["approved_targets_json"])
			if e != nil {
				return nil, e
			}
			members := old["members"]
			if members == nil {
				members, e = q.rows("select id,name,host from servers where id in("+q.listParam()+") order by id", encode(old["ids"]))
				if e != nil {
					return nil, e
				}
			}
			rule["confirmed_json"] = encode(members)
			rule["confirmed_at"] = firstValue(old["confirmedAt"], existing["updated_at"])
			view, err = targetPreview(targets, rule)
			if err != nil {
				return nil, err
			}
		}
		settings, _, _, err := q.operationDefaults(sel)
		if err != nil {
			return nil, err
		}
		strategy := firstValue(input["strategy"], "PARALLEL")
		policy := firstValue(input["failurePolicy"], settings["defaultOperationFailurePolicy"])
		if !slices.Contains([]string{"PARALLEL", "SEQUENTIAL"}, valueText(strategy)) || !slices.Contains([]string{"CONTINUE", "STOP"}, valueText(policy)) || input["maxParallel"] != nil && !inRange(input["maxParallel"], 1, 100, true) || input["timeoutSeconds"] != nil && !inRange(input["timeoutSeconds"], 1, 3600, true) {
			return nil, reject(400, "执行策略无效")
		}
		if strategy == "PARALLEL" {
			policy = "CONTINUE"
		}
		confirm, ok := firstValue(input["requireConfirmation"], true).(bool)
		if !ok {
			return nil, reject(400, "确认选项无效")
		}
		params := firstValue(input["parameters"], object{})
		if obj(params) == nil {
			return nil, reject(400, "方案参数无效")
		}
		config := object{"timing": clock, "target": target, "parameters": params, "strategy": strategy, "maxParallel": firstValue(input["maxParallel"], settings["defaultMaxParallelTargets"]), "timeoutSeconds": firstValue(input["timeoutSeconds"], settings["defaultOperationTimeoutSeconds"]), "failurePolicy": policy, "requireConfirmation": confirm}
		ids := make([]any, 0, len(targets))
		for _, h := range targets {
			ids = append(ids, h.ID)
		}
		approved := object{"hash": view["targetHash"], "ids": ids, "members": view["targets"]}
		steps := []object{}
		if len(ids) > 0 {
			op, e := q.prepareSchedulePreview(object{"owner_id": owner, "source_id": source, "source_version": version}, config, approved, compiled != nil)
			if e != nil {
				return nil, e
			}
			nodes := items(op.payload["steps"])
			chain := obj(op.payload["operationChain"])
			if chain != nil {
				nodes = items(chain["nodes"])
			}
			for _, item := range nodes {
				s := obj(item)
				if chain == nil || s["type"] == "COMMAND" {
					steps = append(steps, object{"name": s["name"], "command": s["command"]})
				}
			}
		}
		hash := selectionHash([]any{name, source, version, v["definition_json"], config, approved["hash"], existing["id"], existing["revision"]})
		if compiled != nil {
			if compiled["targetHash"] != approved["hash"] {
				return nil, reject(409, "画布目标或 SSH 配置已变化，请重新预览")
			}
			hash = selectionHash([]any{hash, compiled["configurationHash"]})
			for _, v := range items(compiled["steps"]) {
				steps = append(steps, obj(v))
			}
		}
		if action == "preview" {
			result := object{"configurationHash": hash, "targets": view["targets"], "steps": steps, "requireConfirmation": confirm, "upcoming": upcoming, "nextRunAt": next}
			if rule != nil {
				result["savedTarget"] = view["savedTarget"]
			}
			return result, nil
		}
		if hash != expected {
			return nil, reject(409, "计划内容、执行版本或目标已变化，请重新预览确认")
		}
		if len(ids) == 0 {
			return nil, reject(400, "当前没有符合条件的服务器，无法保存或启用计划")
		}
		if enabled && next == nil {
			return nil, reject(400, "单次执行时间必须晚于当前时间")
		}
		status := "ENABLED"
		if !enabled {
			status = "DISABLED"
			next = nil
		}
		config["anchorAt"] = at
		approved["confirmedAt"] = at
		if rule != nil {
			if _, err = q.exec("update saved_targets set confirmed_at=?,confirmed_json=? where id=?", at, encode(view["targets"]), sel.Saved); err != nil {
				return nil, err
			}
		}
		var rows []object
		audit := "schedule.update"
		if existing == nil {
			id = uuid.NewString()
			audit = "schedule.create"
			rows, err = q.rows("insert into operation_schedules(id,name,owner_id,kind,source_id,source_version,config_json,approved_targets_json,status,next_run_at,created_at,updated_at) values(?,?,?,'OPERATION_PLAN',?,?,?,?,?,?,?,?) returning *", id, name, owner, source, version, encode(config), encode(approved), status, next, at, at)
		} else {
			rows, err = q.rows("update operation_schedules set name=?,kind='OPERATION_PLAN',source_id=?,source_version=?,config_json=?,approved_targets_json=?,status=?,status_reason=null,next_run_at=?,revision=revision+1,updated_at=? where id=? returning *", name, source, version, encode(config), encode(approved), status, next, at, id)
			if err == nil {
				_, err = q.exec("update operation_schedule_runs set status='SKIPPED',reason='计划已修改，等待中的执行已跳过' where schedule_id=? and status='AWAITING_CONFIRMATION'", id)
			}
		}
		if err != nil {
			return nil, err
		}
		if err = q.audit(audit, "operation-schedule", id, object{"enabled": enabled, "sourceId": source, "sourceVersion": version, "targetIds": ids}); err != nil {
			return nil, err
		}
		out, err := q.presentSchedules(rows)
		if err != nil {
			return nil, err
		}
		return out[0], nil
	})
}
