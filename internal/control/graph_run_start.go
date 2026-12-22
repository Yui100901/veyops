package control

import (
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/flowruntime"
	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

var graphRunKey = regexp.MustCompile("^[A-Za-z0-9_-]{1,120}$")

type graphStart struct {
	operation                            *operationInvocation
	callPath                             []operationCaller
	callEnvironment                      object
	callHosts                            []string
	probingCall                          bool
	callCount                            *int
	scene                                *sceneSelection
	sceneSource                          bool
	triggerRule                          string
	ruleVersion                          int64
	submission                           string
	retryOf                              string
	artifactPins                         *needGraphArtifacts
	upstreamOutputs                      map[string]object
	factPins                             graphFactPins
	factRequests                         needGraphFacts
	probeGuard                           func(*request, string) error
	resourceGuard                        func(*request) error
	upstreamFlow, upstreamRun            string
	gitRule                              *graphRule
	gitEvent                             object
	gitPins                              graphGitPins
	gitValidation                        bool
	project, flowID, key, expected, hash string
	triggerType                          string
	version                              int64
	inputs, sections, targetHashes       object
	defaults                             bool
}

func (q *request) graphStartRequest(defaults, preview, batch bool) (graphStart, error) {
	in := graphStart{flowID: chi.URLParam(q.Request, "flow"), defaults: defaults}
	project, err := resourceParam(q, "project")
	if err != nil {
		return in, err
	}
	in.project = project
	keys := []string{"version"}
	if !defaults {
		keys = append(keys, "inputs")
	}
	if !preview {
		keys = append(keys, "idempotencyKey")
		if !defaults {
			keys = append(keys, "expectedConfigurationHash")
			if batch {
				keys = append(keys, "expectedTargetHashes")
			} else {
				keys = append(keys, "expectedPlanSections")
			}
		}
	}
	b, err := q.body(keys...)
	if err != nil {
		return in, err
	}
	if !flowPath.MatchString(in.flowID) || !inRange(b["version"], 1, 2147483647, true) {
		return in, reject(400, "执行流标识或版本无效")
	}
	in.version = int64(b["version"].(float64))
	in.inputs = obj(b["inputs"])
	if b["inputs"] == nil {
		in.inputs = object{}
	}
	if err := validateGraphInputs(in.inputs); err != nil {
		return in, err
	}
	if preview {
		return in, nil
	}
	in.key = field(b, "idempotencyKey")
	if !graphRunKey.MatchString(in.key) {
		return in, reject(400, "运行提交标识无效")
	}
	if defaults {
		in.hash = selectionHash([]any{"MANUAL_DEFAULTS", in.flowID, in.version})
	} else {
		in.expected = field(b, "expectedConfigurationHash")
		in.sections = obj(b["expectedPlanSections"])
		if !planHash.MatchString(in.expected) || b["expectedPlanSections"] != nil && in.sections == nil {
			return in, reject(400, "运行预览摘要无效")
		}
		if batch {
			in.targetHashes = obj(b["expectedTargetHashes"])
			if b["expectedTargetHashes"] != nil && (in.targetHashes == nil || len(in.targetHashes) > 100) {
				return in, reject(400, "目标预览摘要无效")
			}
			for server, v := range in.targetHashes {
				hash, ok := v.(string)
				if !ok || !buildFilterID(server) || !planHash.MatchString(hash) {
					return in, reject(400, "目标预览摘要无效")
				}
			}
		} else {
			in.hash = graphRunDigest([]any{in.flowID, in.version, in.inputs, in.expected})
		}
	}
	return in, nil
}

func validateGraphInputs(inputs object) error {
	if raw, ok := inputs["dependencyCache"]; ok && raw != "SKIP" && raw != "REBUILD" {
		return reject(400, "临时缓存方式必须是跳过或重建")
	}
	if inputs["sceneId"] != nil && !flowPath.MatchString(field(inputs, "sceneId")) {
		return reject(400, "场景实例标识无效")
	}
	if !known(inputs, "sceneId", "parameters", "value", "serverIds", "dependencyCache") ||
		inputs["parameters"] != nil && (obj(inputs["parameters"]) == nil || len(obj(inputs["parameters"])) > 33) {
		return reject(400, "运行参数必须由流程入口声明，环境变量请在开始节点配置")
	}
	for key, value := range obj(inputs["parameters"]) {
		id, ok := value.(string)
		if name, entry := strings.CutPrefix(key, "input:"); entry {
			_, boolean := value.(bool)
			_, numeric := value.(float64)
			if len(name) > 64 || !variableName.MatchString(name) || !boolean && !numeric && (!ok || !validText(id, 0, 500)) {
				return reject(400, "运行参数类型或格式无效")
			}
			continue
		}
		if key != "workspaceArtifactId" && !strings.HasPrefix(key, "artifact:") || len(key) > 80 || !ok || !buildFilterID(id) {
			return reject(400, "运行参数必须由流程入口声明，环境变量请在开始节点配置")
		}
	}
	if value := inputs["value"]; value != nil {
		if s, ok := value.(string); !ok || !validText(s, 0, 500) {
			return reject(400, "条件值无效")
		}
	}
	if raw := inputs["serverIds"]; raw != nil {
		ids := items(raw)
		if ids == nil || len(ids) > 100 {
			return reject(400, "执行服务器列表无效")
		}
		for _, v := range ids {
			if s, ok := v.(string); !ok || !buildFilterID(s) {
				return reject(400, "执行服务器标识无效")
			}
		}
	}
	return nil
}

func (q *request) previewGraphRun() (any, error) {
	in, err := q.graphStartRequest(false, true, false)
	if err != nil {
		return nil, err
	}
	return q.graphGitTransaction(&in, false, func(q *request) (any, error) {
		plan, err := q.prepareControlRun(in, false)
		if err != nil {
			return nil, err
		}
		return plan.preview, nil
	})
}

func (q *request) startGraphRun() (any, error)      { return q.submitGraphRun(false) }
func (q *request) startGraphDefaults() (any, error) { return q.submitGraphRun(true) }

// The graph lock serializes retries with retirement, project archiving and
// edits. Only advance after committing the entire run, node set and audit.
func (q *request) submitGraphRun(defaults bool) (any, error) {
	in, err := q.graphStartRequest(defaults, false, false)
	if err != nil {
		return nil, err
	}
	var id string
	var replay bool
	runner := q.api.graphRunner()
	result, err := q.graphGitTransaction(&in, true, func(q *request) (any, error) {
		if err := q.lockRunProject(in.project); err != nil {
			return nil, err
		}
		var hash string
		err = q.row("select id,request_hash from execution_flow_runs where project_id=? and created_by=? and idempotency_key=?", in.project, q.user.ID, in.key).Scan(&id, &hash)
		if err == nil {
			if hash != in.hash {
				return nil, reject(409, "此提交标识已用于另一组运行参数")
			}
			replay = true
			_, err = q.currentRunPublication(in, true)
			return nil, err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		plan, err := q.prepareControlRun(in, true)
		if err != nil {
			var p *problem
			if in.sections != nil && errors.As(err, &p) && p.status < 500 {
				return nil, &problem{status: 409, message: "配置已失效，请重新预览", details: object{"changes": []string{p.message}}}
			}
			return nil, err
		}
		if plan.confirm != nil {
			return plan.confirm, nil
		}
		if !defaults && in.expected != plan.digest {
			changes := []string{}
			if in.sections != nil {
				if in.sections["开始配置与交付"] != plan.digest {
					changes = append(changes, "开始配置与交付")
				}
				if !known(in.sections, "开始配置与交付") {
					changes = append(changes, "旧计划中的节点或配置来源已变化")
				}
			}
			return nil, &problem{status: 409, message: "版本、运行参数或实际执行配置已变化，请重新预览", details: object{"changes": changes}}
		}
		id = uuid.NewString()
		return nil, q.insertControlRun(in, plan, id)
	})
	if err != nil || result != nil {
		return result, err
	}
	if err := runner.Advance(q.Context(), id); err != nil && !(replay && errors.Is(err, graphadvance.ErrUnsupported)) {
		return nil, err
	}
	if defaults {
		return object{"outcome": "STARTED", "runId": id, "version": in.version}, nil
	}
	return readSnapshot(operator, func(q *request) (any, error) { return q.graphRunDetail(in.project, id) })(q)
}

func (q *request) lockRunProject(project string) error {
	if runner := q.api.graphRunner(); runner.Guard != nil {
		if err := runner.Guard(q.Context(), q.tx); err != nil {
			return err
		}
	}
	if err := q.graphLock(); err != nil {
		return err
	}
	res, err := q.exec("update projects set updated_at=updated_at where id=? and id<>? and deleted_at is null", project, systemProject)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return reject(404, "项目不存在或已归档")
	}
	return nil
}

type controlRunPlan struct {
	approval                         *releaseRequest
	graphID, server, digest          string
	flow, snapshot, preview, confirm object
	selection                        flowruntime.Selection
}

func (q *request) insertControlRun(in graphStart, p *controlRunPlan, run string) error {
	if !q.api.Plan.Has("flows") {
		return reject(409, "执行链模块未启用")
	}
	if e := q.workspaceEntry(in.project, p.flow); e != nil {
		return e
	}
	if in.triggerType != "" && in.triggerRule == "" {
		return reject(403, "缺少启动规则")
	}
	if e := entryPermitted(in, p.flow); e != nil {
		return e
	}
	if err := q.checkProductionBoundary(in, p); err != nil {
		return err
	}
	if in.gitValidation || at(p.snapshot, "simplified", "sourceValidationOnly") != nil {
		return controlRunUnavailable()
	}
	t := now()
	var err error
	if p.server != "" {
		// The server row was locked before freezing the SSH identity. Preserve
		// FIFO ordering with operations submitted in the same millisecond.
		var lastFlow, lastTask int64
		err := q.row("select (select coalesce(max(created_at),0) from execution_flow_runs where execution_server_id=?),(select coalesce(max(execution_queued_at),0) from task_targets where server_id=?)", p.server, p.server).Scan(&lastFlow, &lastTask)
		if err != nil {
			return err
		}
		if at(p.snapshot, "simplified", "commandDigest") != nil {
			p.snapshot["commandToken"] = uuid.NewString()
		}
		t = max(t, lastFlow+1, lastTask+1)
		if _, err = q.exec(`insert into environments(id,project_id,name,slug,environment_type,created_at,updated_at)
		values(?,?,'执行图','_veyops_graph','CUSTOM',?,?) on conflict(id) do nothing`, deliveryexec.GraphScopeID("delivery-scope", in.project), in.project, t, t); err != nil {
			return err
		}
		if _, err = q.exec(`insert into services(id,project_id,name,slug,service_type,archived_at,created_at,updated_at)
		values(?,?,'项目级产物','_veyops_artifacts','CUSTOM',?,?,?) on conflict(id) do nothing`, deliveryexec.GraphScopeID("unscoped-artifacts", in.project), in.project, t, t, t); err != nil {
			return err
		}

	} else if at(p.snapshot, "simplified", "placement", "location") != "PLATFORM" || at(p.snapshot, "simplified", "commandDigest") != nil {
		return controlRunUnavailable()
	}
	if in.operation != nil {
		if err = q.prepareOperationRecord(in, p, t); err != nil {
			return err
		}
	}
	if err = q.bindDeployment(in, p, run, t); err != nil {
		return err
	}
	if err = q.scheduleEntry(in, p, run, t); err != nil {
		return err
	}
	if _, err = q.exec(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,
		idempotency_key,request_hash,configuration_hash,inputs_json,execution_server_id,created_at,trigger_type,status)
		values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,'QUEUED')`, run, in.project, p.graphID, in.version, in.flowID, p.flow["name"], q.user.ID,
		in.key, in.hash, p.digest, encode(p.snapshot), optionalString(p.server), t, optionalString(in.triggerType)); err != nil {
		return err
	}
	for pos, id := range p.selection.Order {
		n := findObject(items(p.flow["nodes"]), "id", id)
		status, log := "PENDING", ""
		var finished any
		if !slices.Contains(p.selection.Selected, id) {
			status, log, finished = "SKIPPED", "条件分支未被选中。", t
		}
		if _, err = q.exec(`insert into execution_node_runs(id,run_id,node_id,node_type,name,position,status,finished_at,log)
			values(?,?,?,?,?,?,?,?,?)`, uuid.NewString(), run, id, n["type"], n["name"], pos, status, finished, log); err != nil {
			return err
		}
	}
	var parent any
	if in.operation != nil {
		parent = optionalString(in.operation.Parent)
		if err = q.recordOperationRun(in, p, run, t); err != nil {
			return err
		}
	}
	return q.audit("execution-flow.run", "flow-run", run, object{"projectId": in.project, "flowId": in.flowID, "version": in.version, "parentRunId": parent, "triggerType": firstValue(optionalString(in.triggerType), "MANUAL")})
}
