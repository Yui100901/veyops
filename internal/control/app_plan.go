package control

import (
	"encoding/json"
	"github.com/google/uuid"
)

func (q *request) saveAppPlan(t sshTarget, input, preview object) (any, error) {
	engine, pin, id := field(preview, "engine"), field(preview, "fingerprint"), field(preview, "id")
	if id == "" {
		id = uuid.NewString()
	}
	if uuid.Validate(id) != nil || engine == "" {
		return nil, errAppPackage
	}
	backup := input["kind"] == "BACKUP"
	pkg := field(input, "packageId")
	if backup {
		pkg = uuid.NewString()
	}
	if uuid.Validate(pkg) != nil {
		return nil, errAppPackage
	}
	var out object
	if err := json.Unmarshal([]byte(encode(preview)), &out); err != nil {
		return nil, err
	}
	if !backup {
		delete(out, "fingerprint")
	}
	return q.write(operator, false, func(w *request) (any, error) {
		fresh, err := w.sshTargets([]string{t.ID})
		if err != nil || fleetEndpoint(fresh[0]) != fleetEndpoint(t) {
			return nil, reject(409, "服务器连接身份已变化")
		}
		nowMS := now()
		expires := nowMS + 600000
		out["expiresAt"], out["id"] = expires, nil
		if len(items(out["blocks"])) != 0 {
			return out, nil
		}
		if pin == "" {
			return nil, errAppPackage
		}
		if _, err := w.exec("delete from docker_app_transfers where task_id is null and expires_at<?", nowMS); err != nil {
			return nil, err
		}
		if _, err := w.exec(`insert into docker_app_transfers(id,kind,server_id,engine_id,endpoint,actor_id,package_id,request_json,fingerprint,expires_at)
			values(?,?,?,?,?,?,?,?,?,?)`, id, input["kind"], t.ID, engine, fleetEndpoint(t), w.user.ID, pkg, encode(input), pin, expires); err != nil {
			return nil, err
		}
		entries := items(out["actions"])
		if backup {
			entries = items(at(out, "source", "volumes"))
		}
		for _, v := range entries {
			r := obj(v)
			if !backup && r["kind"] != "volume" {
				continue
			}
			if _, err := w.exec("insert into docker_app_transfer_items(plan_id,kind,name,status,detail,updated_at) values(?,'volume',?,'NOT_COPIED','尚未处理',?)", id, r["name"], nowMS); err != nil {
				return nil, err
			}
		}
		if prior := field(input, "retryOf"); prior != "" {
			var task string
			if err := w.row("select p.task_id from docker_app_transfers p join tasks t on t.id=p.task_id where p.id=? and p.actor_id=? and p.kind='RESTORE' and p.package_id=? and p.endpoint=? and p.engine_id=? and t.status in ('FAILED','PARTIAL_FAILED','NEEDS_ATTENTION','CANCELLED','TIMED_OUT')", prior, w.user.ID, pkg, fleetEndpoint(t), engine).Scan(&task); err != nil {
				return nil, reject(409, "原恢复任务已变化")
			}
			if err := w.audit("app-transfer.retry-preview", "task", task, object{"parent": prior, "plan": id}); err != nil {
				return nil, err
			}
		}
		out["id"] = id
		return out, nil
	})
}
