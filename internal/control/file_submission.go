package control

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (a *API) fileSubmissions(r chi.Router) {
	a.direct(r, "POST", "config-files/previews", 201, operator, func(q *request) (any, error) {
		o, e := q.body("path", "validation", "sensitive", "serverIds", "groupId", "referenceServerId", "content")
		if e != nil {
			return nil, e
		}
		return q.makeFilePreview(o)
	})
	a.route(r, "POST", "config-files/previews/{id}/confirm", 201, operator, confirmFile)
	a.route(r, "POST", "config-files/tasks/{id}/restore", 201, operator, restoreFile)
	a.direct(r, "POST", "config-files/tasks/{id}/retry-preview", 201, operator, retryFile)
}
func (q *request) checkOwner(owner any) error {
	if q.user.Role != "ADMIN" && owner != q.user.ID {
		return reject(403, "仅管理员或原操作者可继续操作")
	}
	return nil
}
func (q *request) fileTask(targets []sshTarget, restore bool) (string, error) {
	settings, _, _, e := q.operationDefaults(selectedHosts{})
	if e != nil {
		return "", e
	}
	name := "分发配置文件"
	if restore {
		name = "恢复配置文件上一版"
	}
	payload := object{"steps": []object{{"key": "config-file", "name": name, "command": "", "timeout": 45}}, "strategy": "PARALLEL", "failurePolicy": "CONTINUE", "timeout": 45, "maxParallel": settings["defaultMaxParallelTargets"]}
	return q.enqueueOperation(operationSubmission{kind: "CONFIG_FILE", name: name, payload: payload, targets: targets})
}

func confirmFile(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	o, e := q.body("serverIds", "createServerIds")
	if e != nil {
		return nil, e
	}
	ids, e := fileIDs(o["serverIds"], false)
	if e != nil {
		return nil, e
	}
	create, e := fileIDs(o["createServerIds"], true)
	if e != nil {
		return nil, e
	}
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	// Acquire the same row lock as a confirming Nest instance before reading the claim.
	if _, e = q.exec("update config_file_previews set expires_at=expires_at where id=?", id); e != nil {
		return nil, e
	}
	rs, e := q.rows("select owner_id,targets_json,source_digest,validation,expires_at,task_id,group_id from config_file_previews where id=?", id)
	if e != nil {
		return nil, e
	}
	if len(rs) == 0 {
		return nil, reject(404, "文件预览不存在或已过期")
	}
	p := rs[0]
	if e = q.checkOwner(p["owner_id"]); e != nil {
		return nil, e
	}
	var roster []frozenFile
	if e = json.Unmarshal([]byte(field(p, "targets_json")), &roster); e != nil {
		return nil, e
	}
	var hosts []sshTarget
	var missing []string
	for _, h := range roster {
		if !slices.Contains(ids, h.Target.ID) {
			continue
		}
		hosts = append(hosts, h.Target)
		state := compareFile(h.Reading, field(p, "source_digest"))
		if h.Reading.Token == nil || !targetDigest.MatchString(*h.Reading.Token) || state != "MISSING" && state != "DIFFERENT" {
			return nil, reject(409, "只能分发到已变更或已确认缺失的文件")
		}
		if state == "MISSING" {
			missing = append(missing, h.Target.ID)
		}
	}
	if len(hosts) != len(ids) {
		return nil, reject(400, "请选择报告中的目标")
	}
	slices.Sort(create)
	slices.Sort(missing)
	if !slices.Equal(create, missing) {
		return nil, reject(400, "请逐台确认需要创建的文件")
	}
	if task := field(p, "task_id"); task != "" {
		rows, e := q.rows("select server_id from config_file_changes where task_id=?", task)
		if e != nil {
			return nil, e
		}
		if len(rows) == len(ids) && !slices.ContainsFunc(rows, func(r object) bool { return !slices.Contains(ids, field(r, "server_id")) }) {
			return object{"taskId": task}, nil
		}
		return nil, reject(409, "预览已按其他名单确认")
	}
	if p["expires_at"].(int64) <= now() {
		return nil, reject(409, "预览已过期")
	}
	if group := field(p, "group_id"); group != "" {
		g, err := q.nodeGroup(group, true)
		if err != nil {
			return nil, err
		}
		ids, err := q.serverGroupIDs([]string{group}, false)
		if err != nil {
			return nil, err
		}
		if len(ids) != len(roster) {
			return nil, reject(409, "分组名单变化，请重新预览")
		}
		for i, h := range roster {
			if ids[i] != h.Target.ID || h.MemberRevision > 0 && h.MemberRevision != g.MemberRevision {
				return nil, reject(409, "分组名单变化，请重新预览")
			}
		}
	}
	// Recheck identity on admission; the executor checks again immediately before the write.
	for _, h := range hosts {
		if e = q.frozenHost(h); e != nil {
			return nil, e
		}
	}
	task, e := q.fileTask(hosts, false)
	if e != nil {
		return nil, e
	}
	if _, e = q.exec("update config_file_previews set task_id=? where id=?", task, id); e != nil {
		return nil, e
	}
	for _, h := range hosts {
		if _, e = q.exec("insert into config_file_changes(id,task_id,preview_id,server_id) values(?,?,?,?)", uuid.NewString(), task, id, h.ID); e != nil {
			return nil, e
		}
	}
	return object{"taskId": task}, q.audit("config-file.confirm", "task", task, object{"previewId": id, "serverIds": ids, "createServerIds": create, "validation": p["validation"], "sourceDigest": p["source_digest"]})
}

func (q *request) frozenHost(old sshTarget) error {
	rows, e := q.sshTargets([]string{old.ID})
	if e != nil {
		return e
	}
	h := rows[0]
	if h.Host != old.Host || h.Port != old.Port || h.Username != old.Username || old.Socket != "" && h.Socket != old.Socket || h.CredentialID != old.CredentialID || h.Fingerprint != old.Fingerprint || h.Nonce != old.Nonce {
		return reject(409, "服务器 SSH 身份已变化，请重新核对")
	}
	return nil
}

const fileChanges = `select c.id,c.server_id,c.restore_of,c.result,c.restore_task_id,r.status as restored,t.status,t.created_by,t.finished_at,x.status as target_status,x.started_at,p.id as preview,p.path,p.validation,p.sensitive,p.targets_json,p.encrypted_source from config_file_changes c join tasks t on t.id=c.task_id join task_targets x on x.task_id=t.id and x.server_id=c.server_id join config_file_previews p on p.id=c.preview_id left join tasks r on r.id=c.restore_task_id where t.id=? and t.task_type='CONFIG_FILE' and t.deleted_at is null`

func restoreFile(q *request) (any, error) {
	o, e := q.body("serverId")
	if e != nil {
		return nil, e
	}
	server := field(o, "serverId")
	if _, e = uuid.Parse(server); e != nil {
		return nil, reject(400, "服务器编号无效")
	}
	task := chi.URLParam(q.Request, "id")
	if e = q.graphLock(); e != nil {
		return nil, e
	}
	if _, e = q.exec("update config_file_changes set id=id where task_id=? and server_id=?", task, server); e != nil {
		return nil, e
	}
	rows, e := q.rows(fileChanges, task)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "配置文件任务不存在")
	}
	if e = q.checkOwner(rows[0]["created_by"]); e != nil {
		return nil, e
	}
	idx := slices.IndexFunc(rows, func(r object) bool { return r["server_id"] == server })
	if idx < 0 {
		return nil, reject(409, "原任务没有此目标")
	}
	c := rows[idx]
	applied := c["result"] == "APPLIED" || c["result"] == "UNKNOWN" || c["result"] == nil && c["target_status"] == "NEEDS_ATTENTION" && c["started_at"] != nil
	if !applied || c["restore_of"] != nil || !terminalTask(field(c, "status")) {
		return nil, reject(409, "请选择已结束任务中已写入或结果待核实的目标")
	}
	if c["restore_task_id"] != nil && (!terminalTask(field(c, "restored")) || c["restored"] == "SUCCESS") {
		return object{"taskId": c["restore_task_id"]}, nil
	}
	var hosts []frozenFile
	if e = json.Unmarshal([]byte(field(c, "targets_json")), &hosts); e != nil {
		return nil, e
	}
	i := slices.IndexFunc(hosts, func(h frozenFile) bool { return h.Target.ID == server })
	if i < 0 {
		return nil, reject(409, "原任务缺少目标身份")
	}
	h := hosts[i].Target
	if e = q.frozenHost(h); e != nil {
		return nil, e
	}
	id, e := q.fileTask([]sshTarget{h}, true)
	if e != nil {
		return nil, e
	}
	if _, e = q.exec("insert into config_file_changes(id,task_id,preview_id,server_id,restore_of) values(?,?,?,?,?)", uuid.NewString(), id, c["preview"], server, c["id"]); e != nil {
		return nil, e
	}
	if _, e = q.exec("update config_file_changes set restore_task_id=? where id=?", id, c["id"]); e != nil {
		return nil, e
	}
	return object{"taskId": id}, q.audit("config-file.restore", "task", id, object{"sourceTaskId": task, "serverId": server})
}
func retryFile(q *request) (any, error) {
	o, e := q.body("serverIds")
	if e != nil {
		return nil, e
	}
	ids, e := fileIDs(o["serverIds"], false)
	if e != nil {
		return nil, e
	}
	rows, e := q.rows(fileChanges, chi.URLParam(q.Request, "id"))
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "配置文件任务不存在")
	}
	p := rows[0]
	if e = q.checkOwner(p["created_by"]); e != nil {
		return nil, e
	}
	for _, id := range ids {
		i := slices.IndexFunc(rows, func(r object) bool { return r["server_id"] == id })
		if i < 0 {
			return nil, reject(409, "请选择原任务中的失败目标")
		}
		c := rows[i]
		end, _ := c["finished_at"].(int64)
		if c["restore_of"] != nil || !terminalTask(field(c, "status")) || c["result"] == "APPLIED" || c["restore_task_id"] != nil && (!terminalTask(field(c, "restored")) || c["restored"] == "SUCCESS") || c["encrypted_source"] == nil || end <= time.Now().Add(-7*24*time.Hour).UnixMilli() {
			return nil, reject(409, "无法重试该配置文件目标")
		}
	}
	if q.api.Vault == nil {
		return nil, reject(503, "密钥服务不可用")
	}
	content, e := q.api.Vault.OpenConfigSource(field(p, "preview"), field(p, "encrypted_source"))
	if e != nil {
		return nil, e
	}
	return q.makeFilePreview(object{"serverIds": o["serverIds"], "path": p["path"], "validation": p["validation"], "sensitive": p["sensitive"] == int64(1), "content": content})
}
