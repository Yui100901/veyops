package control

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

func (q *request) checkUpstream(r *graphRule, def object) error {
	if r.kind != "UPSTREAM" {
		return nil
	}
	source := field(r.cfg, "upstreamFlowId")
	if _, err := triggerFlow(def, source); err != nil {
		return reject(400, "发布版本中缺少上游执行流")
	}
	rows, err := q.rows("select flow_id,config_json from execution_graph_triggers where project_id=? and kind='UPSTREAM' and enabled=1 and id<>?", r.project, r.id)
	if err != nil {
		return err
	}
	successors := map[string][]string{}
	for _, row := range rows {
		c, err := parseObject(row["config_json"])
		if err != nil {
			return err
		}
		key := field(c, "upstreamFlowId")
		successors[key] = append(successors[key], field(row, "flow_id"))
	}
	todo, seen := []string{r.flow}, map[string]bool{}
	for len(todo) > 0 {
		key := todo[0]
		todo = todo[1:]
		if key == source {
			return reject(409, "上游触发规则会形成循环，请选择其他入口")
		}
		if !seen[key] {
			seen[key] = true
			todo = append(todo, successors[key]...)
		}
	}
	return nil
}

// Build all target snapshots together. Changes to the server, credential revision,
// workspace, variables or selected flow invalidate the saved automatic approval.
func (q *request) triggerPlans(r *graphRule, def, meta object, commit bool) (graphStart, []*controlRunPlan, string, error) {
	in := graphStart{project: r.project, flowID: r.flow, version: r.version, triggerType: r.kind, inputs: object{}}
	if v := firstValue(meta["value"], r.cfg["inputValue"]); v != nil {
		in.inputs["value"] = v
	}
	if err := validateGraphInputs(in.inputs); err != nil {
		return in, nil, "", err
	}
	flow, err := triggerFlow(def, r.flow)
	if err != nil {
		return in, nil, "", err
	}
	if len(obj(r.cfg["parameterMappings"])) > 0 {
		return in, nil, "", reject(400, "所选执行流没有可自动映射的参数，请核对开始节点")
	}
	if r.cfg["cronMode"] == "POLL" || field(r.cfg, "sourceId") != "" || r.cfg["webhookProtocol"] == "GITEA" || r.cfg["webhookProtocol"] == "BEARER" {
		return in, nil, "", reject(400, "仓库事件和轮询需要绑定可检出的源码与固定分支")
	}
	ids, err := batchServerIDs(in, flow)
	if err != nil {
		return in, nil, "", err
	}
	batch, err := q.graphBatchInputs(in, &controlRunPlan{graphID: r.graph, flow: flow}, ids, commit)
	if err != nil {
		return in, nil, "", err
	}
	plans := make([]*controlRunPlan, len(ids))
	for i := range ids {
		if batch.issues[i] != nil {
			return in, nil, "", batch.issues[i]
		}
		plans[i], err = batch.source.plan(in, batch.targets[i], true)
		if err != nil {
			return in, nil, "", err
		}
	}
	if len(plans) > 0 && at(plans[0].snapshot, "simplified", "commandDigest") != nil {
		if !taskworker.AutomaticGraphEnabled(r.kind) {
			return in, nil, "", reject(403, "自动交付入口 "+r.kind+" 尚未放行")
		}
		var allowed int
		if err = q.row("select count(*) from servers s join credentials c on c.id=s.credential_id where s.id in ("+q.listParam()+") and s.is_active=1 and c.status='ACTIVE' and c.nonce=s.automatic_execution_credential_nonce", encode(ids)).Scan(&allowed); err != nil {
			return in, nil, "", err
		}
		if allowed != len(ids) {
			return in, nil, "", reject(403, "请先复核目标服务器的 SSH 身份并授权自动执行")
		}
	}
	pin := selectionHash([]any{r.project, r.version, r.flow, batch.targets, batch.source.env, batch.source.entries, batch.source.root})
	return in, plans, pin, nil
}

func (q *request) validateTriggerPlan(r *graphRule, def object) error {
	if err := q.checkUpstream(r, def); err != nil {
		return err
	}
	_, _, pin, err := q.triggerPlans(r, def, nil, false)
	if err == nil {
		r.cfg["planPin"] = pin
	}
	return err
}

func (q *request) triggerOwner(r *graphRule) (User, error) {
	var user User
	err := q.row("select id,username,role from users where id=? and role='ADMIN' and status='ACTIVE' and must_change_password=0", r.actor).Scan(&user.ID, &user.Username, &user.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, reject(409, "规则管理员的授权已失效，请重新确认规则")
	}
	return user, err
}

func (q *request) validateTriggerFollow(r *graphRule, def object, version int64, lock bool) error {
	if _, err := q.triggerOwner(r); err != nil {
		return err
	}
	if r.kind == "WEBHOOK" {
		if _, _, err := q.webhookKey(r.cfg, lock, false); err != nil {
			return err
		}
	}
	r.version = version
	return q.validateTriggerPlan(r, def)
}

func (q *request) checkFollowingRules(graph string, def object, version, stamp int64) ([]object, error) {
	rows, err := q.rows("select id from execution_graph_triggers where project_id=? and enabled=1 order by id", q.graphProject())
	if err != nil {
		return nil, err
	}
	var issues []object
	for _, row := range rows {
		r, err := q.loadRule(field(row, "id"))
		if err != nil {
			return nil, err
		}
		if r.cfg["followLatest"] == false {
			continue
		}
		if r.graph != graph {
			return nil, reject(409, "项目执行图归属已变化")
		}
		if err = q.validateTriggerFollow(r, def, version, stamp != 0); err != nil {
			var p *problem
			if !errors.As(err, &p) {
				return nil, err
			}
			msg := "触发器「" + r.name + "」无法跟随新版本，请修改或暂停该规则。" + p.message
			if stamp != 0 {
				return nil, reject(409, msg)
			}
			issues = append(issues, object{"flowId": r.flow, "nodeId": r.flow, "message": msg, "severity": "ERROR"})
			continue
		}
		if stamp == 0 {
			continue
		}
		r.cfg["revision"] = uuid.NewString()
		r.cfg["unpublished"] = false
		if _, err = q.exec("update execution_graph_triggers set version=?,config_json=?,updated_at=? where id=?", version, encode(r.cfg), stamp, r.id); err != nil {
			return nil, err
		}
	}
	return issues, nil
}

func triggerMatches(cfg, meta object) bool {
	return (cfg["repositoryId"] == nil || cfg["repositoryId"] == meta["repositoryId"]) &&
		(cfg["ref"] == nil || cfg["ref"] == meta["ref"]) && strings.HasPrefix(field(meta, "ref"), field(cfg, "refPrefix"))
}
