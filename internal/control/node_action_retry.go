package control

import (
	"encoding/json"
	"strings"

	"github.com/google/uuid"
)

func previewNodeRetry(q *request) (any, error) {
	o, err := q.nodeBody("sourceTaskId", "nodeIds")
	if err != nil {
		return nil, err
	}
	intent := nodeActionIntent{RetryOf: field(o, "sourceTaskId")}
	if _, err = uuid.Parse(intent.RetryOf); err != nil || nodeDecode(o["nodeIds"], &intent.RetryIDs) != nil || len(intent.RetryIDs) == 0 || len(intent.RetryIDs) > 100 || len(distinct(intent.RetryIDs)) != len(intent.RetryIDs) {
		return nil, reject(400, "请选择原任务中 1 至 100 个不同的失败目标")
	}
	for _, id := range intent.RetryIDs {
		if !validText(strings.TrimSpace(id), 1, 256) || strings.ContainsRune(id, 0) {
			return nil, reject(400, "目标编号无效")
		}
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	return q.storeNodePreview(intent)
}

func (q *request) controlsDeviceTask(creator string) bool {
	return (!q.user.Restricted || q.grant != nil) && !q.user.MustChange && (q.user.Role == "ADMIN" || q.user.Role == "OPERATOR" && q.user.ID == creator)
}

func retryUnavailable() error {
	return actionConflict("RETRY_UNAVAILABLE", "所选目标必须是原任务中尚未重试的明确失败项，且设备身份未更换", nil)
}

// A completed, manually initiated flow may lend its original CONTROL
// grant to an explicit failed-only retry. RULE usage is never transferable.
func (q *request) checkRetryGrant(id string) error {
	if e := q.checkTaskGrant(id); e == nil || q.grant == nil || q.grantSource != "MANUAL" {
		return e
	}
	rows, e := q.rows(`select r.flow_id,r.version from project_grant_usage u join execution_node_runs n on n.task_id=u.task_id
 join execution_flow_runs r on r.id=n.run_id join tasks t on t.id=u.task_id
 where u.task_id=? and u.grant_id=? and u.grant_revision=? and u.subject_id=? and u.source='FLOW' and r.project_id=?
 and n.node_type='RESOURCE_ACTION' and r.created_by=u.subject_id and t.created_by=r.created_by and t.origin='FLOW'
 and t.idempotency_key='node-action:flow-'||n.id and t.project_id=r.project_id and r.deleted_at is null and r.trigger_type is null
 and r.finished_at is not null and r.status in ('FAILED','PARTIAL_FAILED') and n.status in ('FAILED','PARTIAL_FAILED')`,
		id, q.grant.ID, q.grant.Revision, q.user.ID, q.grant.Project)
	if e != nil {
		return e
	}
	if len(rows) != 1 {
		return grantDenied()
	}
	_, e = q.currentRunPublication(graphStart{project: q.grant.Project, flowID: field(rows[0], "flow_id"), version: rows[0]["version"].(int64)}, false)
	return e
}

// Use the original ordered operations for both preview and confirmation. In
// particular never expand the source group's current membership on a retry.
func (q *request) loadNodeRetry(intent *nodeActionIntent, source *nodeActionSource) (nodeGroup, error) {
	var group nodeGroup
	if e := q.checkRetryGrant(intent.RetryOf); e != nil {
		return group, e
	}
	query := `select status,created_by,payload_json from tasks where id=? and task_type='NODE_ACTION' and deleted_at is null`
	if q.api.Database.Dialect == "postgres" {
		query += " for share"
	}
	rows, err := q.rows(query, intent.RetryOf)
	if err != nil {
		return group, err
	}
	if len(rows) == 0 {
		return group, reject(404, "原设备任务不存在")
	}
	task := rows[0]
	if !q.controlsDeviceTask(field(task, "created_by")) {
		return group, reject(403, "仅提交者或管理员可以重试设备任务")
	}
	if !terminalTask(field(task, "status")) {
		return group, actionConflict("TASK_ACTIVE", "请等待原任务结束后再选择失败目标", nil)
	}
	var payload struct {
		Action deviceAction `json:"nodeAction"`
	}
	if json.Unmarshal([]byte(field(task, "payload_json")), &payload) != nil || !validNodeKey(payload.Action.Capability.ID) {
		return group, retryUnavailable()
	}
	a := payload.Action
	if q.api.Vault == nil {
		return group, reject(503, "执行凭据服务未就绪")
	}
	parameters, err := q.api.Vault.OpenBound("node-task/"+intent.RetryOf, a.ParametersSealed, gatewayPacketLimit)
	if err != nil {
		return group, actionConflict("SOURCE_UNAVAILABLE", "原动作参数不可用", nil)
	}
	var original object
	if json.Unmarshal([]byte(parameters), &original) != nil || original == nil {
		return group, retryUnavailable()
	}
	// A late or conflicting success is evidence against replaying a failed
	// operation. Serialize with recordNodeReceipt before reading its evidence.
	if q.api.Database.Dialect == "postgres" {
		if _, err = q.rows("select operation_id from node_action_targets where task_id=? and node_id in ("+q.listParam()+") order by position for update", intent.RetryOf, encode(intent.RetryIDs)); err != nil {
			return group, err
		}
	}
	rows, err = q.nodeRetryCandidates(intent.RetryOf, a.Capability, intent.RetryIDs)
	if err != nil {
		return group, err
	}
	if len(rows) != len(intent.RetryIDs) || len(rows) == 0 {
		return group, retryUnavailable()
	}
	for _, r := range rows {
		m := nodeGroupMember{field(r, "id"), field(r, "name"), field(r, "type_id"), field(r, "type_name"), field(r, "state")}
		group.Members = append(group.Members, m)
		group.addMember(m.ID, m.TypeID, m.TypeName)
	}
	if group.Composition != "SINGLE_TYPE" {
		return group, retryUnavailable()
	}
	*source = a.Source
	source.Flow = nil
	intent.Capability, intent.Parameters, intent.Policy, intent.RetryIDs = a.Capability, original, a.Policy, group.NodeIDs
	return group, nil
}

func (q *request) nodeRetryCandidates(task string, ref nodeCapabilityRef, ids []string) ([]object, error) {
	return q.rows(`select n.id,n.name,n.type_id,t.name as type_name,n.state
 from node_action_targets x join nodes n on n.id=x.node_id and n.type_id=x.type_id
 join node_types t on t.id=n.type_id
 join node_operation_routes frozen on frozen.operation_id=x.operation_id
 left join node_gateway_devices d on d.node_id=x.node_id and d.gateway_id=x.gateway_id and d.external_id=x.external_id
 left join node_channel_routes live on live.node_id=x.node_id and live.purpose='DISPATCH' and live.capability_id=x.capability_id
 where ((frozen.protocol='GATEWAY' and d.node_id is not null and live.node_id is null) or
 (frozen.protocol<>'GATEWAY' and live.endpoint_id=frozen.endpoint_id and live.external_id=frozen.external_id and live.revision=frozen.route_revision))
 and x.task_id=? and x.status='FAILED' and x.retry_task_id is null and n.state<>'REMOVED'
 and not exists (select 1 from node_receipt_evidence e where e.operation_id=x.operation_id
  and e.outcome='SUCCESS' and (x.resolved_at is null or e.received_at>x.resolved_at))
 and x.capability_id=? and x.capability_version=? and x.node_id in (`+q.listParam()+`)
 order by x.position`, task, ref.ID, ref.Version, encode(ids))
}

// A second preview racing a successful confirmation must not fork another
// retry for the same operation. Roll back the new task if any claim fails.
func (q *request) linkNodeRetry(intent nodeActionIntent, id string) error {
	result, e := q.exec(`update node_action_targets set retry_task_id=? where task_id=? and status='FAILED'
 and retry_task_id is null and node_id in (`+q.listParam()+`)`, id, intent.RetryOf, encode(intent.RetryIDs))
	if e != nil {
		return e
	}
	count, e := result.RowsAffected()
	if e != nil {
		return e
	}
	if count != int64(len(intent.RetryIDs)) {
		return retryUnavailable()
	}
	return q.audit("node.action.retry", "task", id, object{"sourceTaskId": intent.RetryOf, "targetCount": count})
}

func (q *request) deviceTaskPermissions(row object, targets []object) error {
	if !q.controlsDeviceTask(field(row, "createdBy")) {
		return nil
	}
	if !terminalTask(field(row, "status")) {
		row["canCancel"] = row["status"] == "PENDING" || row["status"] == "RUNNING"
		return nil
	}
	if f := obj(at(row, "nodeAction", "source", "flow")); f != nil && q.grant == nil {
		scoped := *q
		grant, e := q.grantFor(field(f, "projectId"), field(f, "grantId"), q.user.ID, "CONTROL")
		if e != nil {
			return nil
		}
		scoped.grant, scoped.grantSource = grant, "MANUAL"
		return scoped.deviceTaskPermissions(row, targets)
	}
	if err := q.checkRetryGrant(field(row, "id")); err != nil {
		return nil
	}
	ids := []string{}
	for _, target := range targets {
		if target["status"] == "FAILED" && target["retryTaskId"] == nil {
			ids = append(ids, field(target, "nodeId"))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var ref nodeCapabilityRef
	if nodeDecode(at(row, "nodeAction", "capability"), &ref) != nil {
		return nil
	}
	c, e := q.nodeCapability(ref.ID, ref.Version)
	if e != nil {
		return e
	}
	if c.Policy.Retry != "MANUAL_FAILED" || !q.canControlNode(nodeBinding{nodeCapability: c, Enabled: true}) {
		return nil
	}
	candidates, e := q.nodeRetryCandidates(field(row, "id"), ref, ids)
	if e != nil {
		return e
	}
	eligible := map[string]bool{}
	for _, r := range candidates {
		eligible[field(r, "id")] = true
	}
	for _, r := range targets {
		if eligible[field(r, "nodeId")] {
			r["canRetry"] = true
		}
	}
	return nil
}
