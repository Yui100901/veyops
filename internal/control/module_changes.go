package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/Yui100901/veyops/internal/modules"
)

type moduleChange struct {
	Revision  int64         `json:"revision"`
	Module    string        `json:"module"`
	Action    string        `json:"action"`
	Phase     string        `json:"phase"`
	Actor     string        `json:"actorId"`
	Reason    string        `json:"reason"`
	Problem   string        `json:"problem,omitempty"`
	Created   int64         `json:"createdAt"`
	Updated   int64         `json:"updatedAt"`
	Deadline  int64         `json:"deadline,omitempty"`
	Impact    *moduleImpact `json:"impact"`
	selection string
	enabled   []string
}

func (c *moduleChange) busy() bool { return c.Phase == "DRAINING" || c.Phase == "ENABLING" }
func (q *request) latestModuleChange() (*moduleChange, error) {
	var c moduleChange
	var raw, enabled string
	e := q.row(`select revision,module_id,action,phase,actor_id,reason,problem,created_at,updated_at,
 coalesce(deadline_at,0),impact_json,selection,enabled_json from module_changes order by revision desc limit 1`).
		Scan(&c.Revision, &c.Module, &c.Action, &c.Phase, &c.Actor, &c.Reason, &c.Problem, &c.Created, &c.Updated, &c.Deadline, &raw, &c.selection, &enabled)
	if errors.Is(e, sql.ErrNoRows) {
		return &moduleChange{Phase: "INITIAL"}, nil
	}
	if e != nil {
		return nil, e
	}
	if json.Unmarshal([]byte(raw), &c.Impact) != nil || c.Impact == nil || c.Impact.Module != c.Module || c.Impact.Action != c.Action || c.Impact.Revision+1 != c.Revision || json.Unmarshal([]byte(enabled), &c.enabled) != nil {
		return nil, errors.New("模块变更记录损坏，请核查数据库或使用隔离备份")
	}
	return &c, nil
}
func moduleSelection(p *modules.Plan) string {
	return selectionHash([]any{p.InstalledNames(), p.Initial()})
}
func (c *moduleChange) publish(p *modules.Plan) error {
	var draining []string
	if c.Phase == "DRAINING" {
		draining = c.Impact.Affected
	}
	return p.Publish(c.Revision, c.enabled, draining)
}

// Read-only startup reconciliation also runs before the handoff check. An
// offline change of installation cannot take ownership away from a drain.
func (a *API) RestoreModules(ctx context.Context) error {
	q := a.recoveryRequest(ctx)
	c, e := q.latestModuleChange()
	if e != nil {
		return e
	}
	if c.Revision == 0 {
		return nil
	}
	p := a.Plan
	if moduleSelection(p) != c.selection {
		if c.busy() {
			return fmt.Errorf("请恢复原安装清单完成模块变更 #%d 再切换", c.Revision)
		}
		// A new offline selection may add providers. Never silently resurrect
		// a module that an administrator explicitly stopped online.
		rows, err := q.rows("select action,affected_json from module_changes where phase in ('DISABLED','ENABLED') order by revision")
		if err != nil {
			return err
		}
		disabled := map[string]bool{}
		for _, row := range rows {
			var ids []string
			if err = json.Unmarshal([]byte(field(row, "affected_json")), &ids); err != nil {
				return err
			}
			for _, id := range ids {
				disabled[id] = row["action"] == "DISABLE"
			}
		}
		for _, id := range p.Initial() {
			if disabled[id] && p.Has(id) {
				_, remaining, err := p.Change(id, "DISABLE")
				if err != nil {
					return err
				}
				if err = p.Publish(c.Revision, remaining, nil); err != nil {
					return err
				}
			}
		}
		c.enabled = p.Names()
	}
	return c.publish(p)
}

func (a *API) CheckModuleRevision(ctx context.Context) error {
	c, e := a.recoveryRequest(ctx).latestModuleChange()
	if e != nil {
		return e
	}
	if c.Revision != a.Plan.Revision() || c.Revision > 0 && ((c.Phase == "DRAINING") != a.Plan.InDrain() || c.selection == moduleSelection(a.Plan) && !slices.Equal(c.enabled, a.Plan.Names())) {
		return errors.New("交接期间模块状态已变化，请重新启动并检查运行清单")
	}
	return nil
}

func (q *request) moduleManagement() (any, error) {
	if q.api.Plan == nil {
		return nil, reject(404, "需要独立运行模式")
	}
	c, e := q.latestModuleChange()
	if e != nil {
		return nil, e
	}
	history, e := q.rows(`select revision,module_id as "module",action,phase,actor_id as "actorId",reason,problem,created_at as "createdAt",updated_at as "updatedAt",affected_json from module_changes order by revision desc limit 50`)
	if e != nil {
		return nil, e
	}
	for _, row := range history {
		var names []string
		if e = json.Unmarshal([]byte(field(row, "affected_json")), &names); e != nil {
			return nil, e
		}
		row["affected"] = names
		delete(row, "affected_json")
	}
	capabilities, e := q.moduleCapabilities()
	if e != nil {
		return nil, e
	}
	var waiting, tasks, runs, unknown int64
	if c.Revision > 0 {
		e = q.row(`select
 (select count(*) from node_action_targets t join module_drain_work d on t.task_id=d.work_id and d.kind='TASK' where d.revision=? and t.status in (`+inFlightTargets+`)),
 (select count(*) from tasks t join module_drain_work d on t.id=d.work_id and d.kind='TASK' where d.revision=? and t.status in (`+liveModuleTasks+`)),
 (select count(*) from execution_flow_runs r join module_drain_work d on r.id=d.work_id and d.kind='RUN' where d.revision=? and r.status in (`+liveModuleRuns+`)),
 (select count(*) from node_action_targets t join module_drain_work d on t.task_id=d.work_id and d.kind='TASK' where d.revision=? and t.status='NEEDS_ATTENTION')`,
			c.Revision, c.Revision, c.Revision, c.Revision).Scan(&waiting, &tasks, &runs, &unknown)
		if e != nil {
			return nil, e
		}
	}
	return object{"definitions": modules.Definitions(), "capabilities": capabilities, "current": c, "history": history, "progress": object{"waiting": waiting, "tasks": tasks, "runs": runs, "needsAttention": unknown}}, nil
}

// Return the scoped snapshot confirmed at the time, even if the objects
// were later renamed, removed or disabled. History never authorizes a replay.
func (q *request) moduleHistoryImpact() (any, error) {
	rev, e := strconv.ParseInt(chi.URLParam(q.Request, "revision"), 10, 64)
	if rev < 1 || e != nil {
		return nil, reject(400, "变更版本无效")
	}
	var raw string
	e = q.row("select impact_json from module_changes where revision=?", rev).Scan(&raw)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, reject(404, "没有找到该变更")
	}
	if e != nil {
		return nil, e
	}
	var impact moduleImpact
	if json.Unmarshal([]byte(raw), &impact) != nil || impact.Revision != rev-1 {
		return nil, errors.New("模块影响清单损坏")
	}
	impact.Token = ""
	return &impact, nil
}

func (q *request) checkModuleRevision() (int64, error) {
	p := q.api.Plan
	if p == nil {
		return 0, reject(404, "需要独立运行模式")
	}
	c, e := q.latestModuleChange()
	if e != nil {
		return 0, e
	}
	if c.busy() || c.Revision != p.Revision() {
		return 0, reject(409, "模块变更尚未完成，请刷新后重试")
	}
	return c.Revision, nil
}
func (q *request) modulePreflight() (any, error) {
	b, e := q.body("module", "action")
	if e != nil {
		return nil, e
	}
	if _, e = q.checkModuleRevision(); e != nil {
		return nil, e
	}
	return q.moduleImpact(field(b, "module"), field(b, "action"))
}
func (q *request) applyModuleChange() (any, error) {
	p := q.api.Plan
	if p == nil {
		return nil, reject(404, "需要独立运行模式")
	}
	b, e := q.body("module", "action", "expectedRevision", "affected", "token", "reason", "timeoutSeconds")
	if e != nil {
		return nil, e
	}
	reason := strings.TrimSpace(field(b, "reason"))
	if !validText(reason, 1, 240) || nodeSecret.MatchString(reason) || secretAssignment.MatchString(reason) {
		return nil, reject(400, "请填写不含密钥的变更原因（最多 240 字）")
	}
	seconds := 30
	if b["timeoutSeconds"] != nil {
		seconds = nodeInt(b["timeoutSeconds"])
	}
	if seconds < 1 || seconds > 600 {
		return nil, reject(400, "排空时限须为 1 到 600 秒")
	}
	defer p.Exclusive()()
	var c moduleChange
	_, e = q.write(admin, false, func(q *request) (any, error) {
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		if q.api.moduleOwner != nil {
			if err := q.api.moduleOwner(q.Context(), q.tx); err != nil {
				return nil, reject(409, "当前执行端未取得所有权")
			}
		}
		rev, err := q.checkModuleRevision()
		if err != nil {
			return nil, err
		}
		if err = nodeRevision(b, rev); err != nil {
			return nil, err
		}
		preview, err := q.moduleImpact(field(b, "module"), field(b, "action"))
		if err != nil {
			return nil, err
		}
		var ack []string
		if preview.Token != field(b, "token") || nodeDecode(b["affected"], &ack) != nil || !slices.Equal(ack, preview.Affected) {
			return nil, reject(409, "依赖或影响清单已变化，请重新预检并确认全部关联模块")
		}
		stamp := now()
		c = moduleChange{Revision: rev + 1, Module: preview.Module, Action: preview.Action, Phase: "ENABLING", Actor: q.user.ID, Reason: reason, Created: stamp, Updated: stamp, Impact: preview, selection: moduleSelection(p), enabled: p.Names()}
		if c.Action == "DISABLE" {
			c.Phase = "DRAINING"
			c.Deadline = stamp + int64(seconds)*1000
			c.enabled = preview.Enabled
		}
		if _, err = q.exec(`insert into module_changes(revision,module_id,action,phase,selection,enabled_json,affected_json,actor_id,reason,impact_json,created_at,updated_at,deadline_at)
 values(?,?,?,?,?,?,?,?,?,?,?,?,nullif(cast(? as bigint),0))`, c.Revision, c.Module, c.Action, c.Phase, c.selection, encode(c.enabled), encode(preview.Affected), q.user.ID, reason, encode(preview), stamp, stamp, c.Deadline); err != nil {
			return nil, err
		}
		if c.Phase == "DRAINING" {
			if err = q.beginDrain(&c); err != nil {
				return nil, err
			}
		}
		return nil, q.audit("module.change", "module", c.Module, object{"phase": c.Phase, "reason": reason, "revision": c.Revision, "affected": preview.Affected, "counts": preview.Counts})
	})
	if e != nil {
		return nil, e
	}
	if e = c.publish(p); e != nil {
		return nil, e
	}
	return c, nil
}
