package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/google/uuid"
)

type fleetApproval struct {
	Items      []string
	Attempt    int
	Volumes    bool
	FailedOnly bool
}

func fleetInput(b object) (fleetApproval, error) {
	a := fleetApproval{}
	items, ok := b["items"].([]any)
	vol, valid := b["volumes"].(bool)
	if !ok || !valid || len(items) == 0 || len(items) > 120 || !inRange(b["attempt"], 0, 1000, true) {
		return a, reject(400, "请核对勾选项、批次和卷确认")
	}
	if v, present := b["failedOnly"]; present {
		var ok bool
		if a.FailedOnly, ok = v.(bool); !ok {
			return a, reject(400, "失败项重试参数无效")
		}
	}
	a.Volumes = vol
	a.Attempt = int(b["attempt"].(float64))
	seen := map[string]bool{}
	for _, v := range items {
		id, ok := v.(string)
		if !ok || uuid.Validate(id) != nil || seen[id] {
			return a, reject(400, "勾选项无效或重复")
		}
		seen[id] = true
		a.Items = append(a.Items, id)
	}
	slices.Sort(a.Items)
	return a, nil
}
func fleetEndpoint(t sshTarget) string {
	return selectionHash([]any{t.ID, t.Host, t.Port, t.Username, t.Fingerprint, t.Socket, t.CredentialID, t.Nonce})
}
func (q *request) confirmFleet() (any, error) {
	id, e := resourceParam(q, "id")
	if e != nil {
		return nil, e
	}
	b, e := q.body("items", "attempt", "volumes", "failedOnly")
	if e != nil {
		return nil, e
	}
	a, e := fleetInput(b)
	if e != nil {
		return nil, e
	}
	var actor, kind string
	var attempt int
	var expires int64
	e = q.row("update docker_fleet_batches set attempt=attempt where id=? returning actor,kind,attempt,expires_at", id).Scan(&actor, &kind, &attempt, &expires)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, reject(404, "未找到批次")
	}
	if e != nil {
		return nil, e
	}
	if (actor != q.user.ID || kind == "CLEAN") && q.user.Role != "ADMIN" {
		return nil, reject(403, "没有权限确认此批次")
	}
	// Legacy SYNC previews carry no Go registry pins. Keep both validation and
	// dispatch with their active owner, never accept such a plan in standalone.
	if kind == "SYNC" && q.api.SharedGraph != nil {
		return graphInvocation{q.raw}, nil
	}
	if attempt == a.Attempt+1 {
		// Replaying an accepted request must not confirm different items or waive the volume acknowledgement.
		var raw string
		e = q.row("select details_json from audit_logs where resource_id=? and resource_type='docker-fleet' and action='docker.fleet.confirm' order by created_at desc,id desc limit 1", id).Scan(&raw)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return nil, e
		}
		var last struct {
			Attempt    int
			Selected   []string
			Volumes    bool
			FailedOnly bool
		}
		if json.Unmarshal([]byte(raw), &last) == nil {
			slices.Sort(last.Selected)
			if last.Attempt == attempt && slices.Equal(last.Selected, a.Items) && last.Volumes == a.Volumes && last.FailedOnly == a.FailedOnly {
				return object{"id": id, "attempt": attempt}, nil
			}
		}
		return nil, reject(409, "该轮已确认，请刷新批次记录")
	}
	if attempt != a.Attempt || attempt == 0 && now() > expires || kind == "CLEAN" && attempt > 0 {
		return nil, reject(409, "请根据最新记录重新预检")
	}
	if a.FailedOnly && (attempt == 0 || kind == "CLEAN") {
		return nil, reject(409, "当前批次不能重试失败项")
	}
	rows, e := q.rows("select i.id,i.server_id,i.name,i.item_kind,i.plan,i.status,i.task_id,t.status as task_status from docker_fleet_items i left join tasks t on t.id=i.task_id where i.batch_id=? and i.id in("+q.listParam()+") order by i.server_id,i.id", id, encode(a.Items))
	if e != nil {
		return nil, e
	}
	if len(rows) != len(a.Items) {
		return nil, reject(400, "选择项不属于当前批次")
	}
	if attempt > 0 {
		var active bool
		e = q.row("select exists(select 1 from docker_fleet_items i join tasks t on t.id=i.task_id where i.batch_id=? and t.status not in ('SUCCESS','FAILED','CANCELLED','TIMED_OUT','PARTIAL_FAILED','NEEDS_ATTENTION','SKIPPED'))", id).Scan(&active)
		if e != nil {
			return nil, e
		}
		if active {
			return nil, reject(409, "上一轮还有任务运行中")
		}
	}
	titles := map[string]string{"CLEAN": "回收资源", "SYNC": "镜像同步", "EXPORT": "离线镜像集"}
	for _, row := range rows {
		status := field(row, "status")
		item := field(row, "id")
		ik := field(row, "item_kind")
		if titles[kind] == "" || status == "BLOCKED" || status == "PROTECTED" || attempt == 0 && status != "READY" || attempt > 0 && row["task_id"] == nil {
			return nil, reject(400, "只能确认通过预检的项目")
		}
		if a.FailedOnly {
			taskStatus := field(row, "task_status")
			receipt := fleetItemStatus(status, taskStatus)
			if !fleetFinalTask(taskStatus) || (receipt != "FAILED" && receipt != "UNKNOWN") {
				return nil, reject(409, "所选项中有未失败或尚未结束的任务")
			}
		}
		if ik == "volume" && !a.Volumes {
			return nil, reject(400, "须单独确认删除所选卷内文件")
		}
		if kind == "EXPORT" && status == "DONE" {
			continue
		}
		var plan struct {
			Endpoint     string
			RegistryPins [2]string
			Value        json.RawMessage
		}
		if e = json.Unmarshal([]byte(field(row, "plan")), &plan); e != nil {
			return nil, e
		}
		targets, e := q.sshTargets([]string{field(row, "server_id")})
		if e != nil {
			return nil, e
		}
		if plan.Endpoint != fleetEndpoint(targets[0]) {
			return nil, reject(409, "目标服务器或凭据已变化，请重新预检")
		}
		if kind == "SYNC" {
			var raw string
			if e = q.row("select options from docker_fleet_batches where id=?", id).Scan(&raw); e != nil {
				return nil, e
			}
			var p fleetPreview
			if json.Unmarshal([]byte(raw), &p) != nil {
				return nil, reject(409, "镜像仓库预检无效")
			}
			r, err := p.registries(q)
			if err != nil {
				return nil, err
			}
			if r.pins() != plan.RegistryPins {
				return nil, reject(409, "仓库或凭据已变化，请重新预检")
			}
		}
		if kind == "CLEAN" {
			var v struct {
				Kind, Name, Engine, Identity string
				Refs                         []string
			}
			if json.Unmarshal(plan.Value, &v) != nil || v.Engine == "" || v.Identity == "" || v.Kind != ik || v.Name != field(row, "name") || v.Refs == nil || len(v.Refs) > 0 || (ik != "image" && ik != "volume") {
				return nil, reject(409, "资源身份或引用无法确认，请重新预检")
			}

		}
		name := []rune(field(row, "name"))
		task, e := q.enqueueOperation(operationSubmission{kind: "DOCKER_FLEET", name: titles[kind] + " · " + string(name[:min(len(name), 80)]), confirmation: "fleet:" + item + ":" + strconv.Itoa(attempt+1), targets: targets, payload: object{"fleetItemId": item, "steps": []object{{"key": "fleet", "name": titles[kind], "command": ""}}, "strategy": "SEQUENTIAL", "maxParallel": 1, "failurePolicy": "STOP", "timeout": 1800}})
		if e != nil {
			return nil, e
		}
		if _, e = q.exec("update docker_fleet_items set attempt=?,task_id=?,status='QUEUED',message='已排队', digest=null where id=?", attempt+1, task, item); e != nil {
			return nil, e
		}
	}
	attempt++
	if _, e = q.exec("update docker_fleet_batches set attempt=? where id=?", attempt, id); e != nil {
		return nil, e
	}
	return object{"id": id, "attempt": attempt}, q.audit("docker.fleet.confirm", "docker-fleet", id, object{"attempt": attempt, "selected": a.Items, "volumes": a.Volumes, "failedOnly": a.FailedOnly})
}
