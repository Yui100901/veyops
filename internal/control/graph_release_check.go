package control

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/release"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/go-chi/chi/v5"
)

type inspectionIDs struct{ project, run, node, server string }
type recordedRelease struct {
	id, key string
	compose deliveryexec.ComposeVersion
}
type releaseInspection struct {
	targetID, root, compose, revision, active string
	target                                    sshTarget
	probe                                     string
	attempt, previous                         recordedRelease
	successful, exclusive, commands           bool
}

func (i inspectionIDs) record(q *request, byID, byTask string) (object, error) {
	if byID == "" && byTask == "" {
		return nil, nil
	}
	filter, value := "d.id=?", byID
	if byID == "" {
		filter, value = "r.task_id=?", byTask
	}
	rows, err := q.rows(`select d.id,d.service_id,d.environment_id,d.previous_deployment_id,d.deploy_path,d.release_snapshot_json,d.compose_release_json
  from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id
  where r.project_id=? and d.server_id=? and `+filter+" order by d.started_at desc nulls last,d.id desc limit 1", i.project, i.server, value)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

func hasHooks(snapshot object) bool {
	def := obj(snapshot["definition"])
	for _, k := range []string{"startCommand", "stopCommand", "healthCheckCommand"} {
		if field(def, k) != "" {
			return true
		}
	}
	return false
}

func (i inspectionIDs) evidence(row object, root, service, env, kind string) recordedRelease {
	if row == nil || row["service_id"] != service || row["environment_id"] != env || deliveryexec.ReleaseRoot(field(row, "deploy_path")) != root {
		return recordedRelease{}
	}
	var snapshot deliveryexec.ReleaseSnapshot
	if json.Unmarshal([]byte(field(row, "release_snapshot_json")), &snapshot) != nil || !buildFilterID(snapshot.ReleaseKey) ||
		snapshot.ProjectID != i.project || snapshot.ServiceID != service || snapshot.EnvironmentID != env || snapshot.Definition.ArtifactType != kind || deliveryexec.ReleaseRoot(snapshot.Definition.DeployPath) != root {
		return recordedRelease{}
	}
	version := recordedRelease{id: field(row, "id"), key: snapshot.ReleaseKey}
	if kind == "DOCKER_IMAGE" {
		if json.Unmarshal([]byte(field(row, "compose_release_json")), &version.compose) != nil || version.compose.ComposeProject != deliveryexec.ComposeProject(i.project, service, root) {
			return recordedRelease{}
		}
	}
	return version
}

func (i inspectionIDs) load(q *request) (releaseInspection, error) {
	var check releaseInspection
	rows, err := q.rows(`select n.node_type,n.output_json,r.created_by,r.inputs_json,t.id as task_id,t.status as task_status,t.payload_json,
 x.id as target_id,x.status as target_status from execution_node_runs n join execution_flow_runs r on r.id=n.run_id
 join projects p on p.id=r.project_id join tasks t on t.id=n.task_id join task_targets x on x.task_id=t.id
 where r.id=? and r.project_id=? and r.project_id<>? and r.deleted_at is null and p.deleted_at is null and t.deleted_at is null
 and n.node_id=? and n.node_type in ('DEPLOY_ARTIFACT','ROLLBACK_ARTIFACT','HEALTH_CHECK') and x.server_id=? limit 2`, i.run, i.project, systemProject, i.node, i.server)
	if err != nil {
		return check, err
	}
	if len(rows) != 1 {
		return check, reject(404, "找不到该执行节点的发布目标")
	}
	row := rows[0]
	if q.user.Role != "ADMIN" && row["created_by"] != q.user.ID {
		return check, reject(403, "仅管理员或本次执行的操作员可以核查目标")
	}
	inputs, err := parseObject(row["inputs_json"])
	if err != nil || obj(inputs["simplified"]) == nil {
		return check, reject(409, "该运行缺少发布快照，仅供查看")
	}
	if !terminalTask(field(row, "task_status")) {
		return check, reject(409, "请等待原任务结束后再核查发布")
	}
	out, _ := parseObject(row["output_json"])
	observed := findObject(items(at(out, "release", "targets")), "serverId", i.server)
	switch row["target_status"] {
	case "NEEDS_ATTENTION", "FAILED", "TIMED_OUT":
	default:
		if row["node_type"] != "HEALTH_CHECK" || observed["health"] != "UNKNOWN" {
			return check, reject(409, "此目标暂无需要核查的发布或健康检查结果")
		}
	}
	check.targetID = field(row, "target_id")
	payload, _ := parseObject(row["payload_json"])
	health := findObject(items(at(payload, "graphModule", "healthCheck", "release", "targets")), "serverId", i.server)
	attempt, err := i.record(q, field(health, "deploymentId"), field(row, "task_id"))
	if err != nil {
		return check, err
	}
	snapshot, _ := parseObject(attempt["release_snapshot_json"])
	if attempt["release_snapshot_json"] == nil {
		snapshot = obj(payload["pipeline"])
	}
	graph := obj(snapshot["graphDeployment"])
	def := obj(snapshot["definition"])
	service, environment := field(snapshot, "serviceId"), field(snapshot, "environmentId")
	if graph == nil || snapshot["projectId"] != i.project || !buildFilterID(service) || !buildFilterID(environment) {
		return check, nil
	}
	root := deliveryexec.ReleaseRoot(field(def, "deployPath"))
	if root == "" {
		return check, nil
	}
	explicit := field(obj(graph["targetPaths"]), i.server)
	if explicit != "" {
		root = deliveryexec.ReleaseRoot(explicit)
		if root == "" {
			return check, nil
		}
	}
	kind, method := field(def, "artifactType"), field(graph, "method")
	location := root
	switch {
	case method == "FILE" && kind == "FILE":
	case method == "COMPOSE" && kind == "DOCKER_IMAGE":
		check.compose = deliveryexec.ComposeProject(i.project, service, root)
		if explicit == "" && graph["composeProject"] != check.compose {
			return check, nil
		}
		location = check.compose
	default:
		return check, nil
	}
	command, err := release.LinkProbe(release.LockRequest{ProjectID: i.project, ServiceID: service, EnvironmentID: environment, RunID: i.run, Root: root, Graph: true})
	if err != nil {
		return check, nil
	}
	check.root, check.probe = root, command
	key := jsJSON([]string{i.project, service, i.server, method, location})
	current, err := q.rows(`select d.id,d.status,d.release_scope_key,d.release_path_key,d.deploy_path,d.environment_id,d.service_id,r.project_id
 from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id where d.server_id=?
 and (d.activated_at is not null or d.status='SUCCESS')
 and (d.release_scope_key=? or d.release_path_key=? or (d.service_id=? and d.environment_id=? and d.deploy_path is not null))
 order by coalesce(d.activated_at,d.started_at) desc nulls last,d.id desc`, i.server, key, root, service, environment)
	if err != nil {
		return check, err
	}
	check.exclusive = true
	assigned := false
	for _, record := range current {
		dir := deliveryexec.ReleaseRoot(field(record, "deploy_path"))
		if record["release_scope_key"] == key {
			if check.active == "" {
				check.active, check.successful = field(record, "id"), record["status"] == "SUCCESS" && record["project_id"] == i.project && record["service_id"] == service && record["environment_id"] == environment && dir == root
			}
		} else if dir == root || record["release_path_key"] == root {
			check.exclusive = false
		}
		if !assigned && record["service_id"] == service && record["environment_id"] == environment && record["deploy_path"] != nil {
			assigned = true
			if dir != root && (graph["targetPaths"] != nil || strings.Contains(root, "/.deployments/")) {
				check.exclusive = false
			}
		}
	}
	previousID := field(attempt, "previous_deployment_id")
	if attempt == nil {
		previousID = check.active
	}
	if previousID == attempt["id"] {
		previousID = ""
	}
	previous, err := i.record(q, previousID, "")
	if err != nil {
		return check, err
	}
	previousSnapshot, _ := parseObject(previous["release_snapshot_json"])
	check.commands = hasHooks(snapshot) || hasHooks(previousSnapshot)
	check.attempt = i.evidence(attempt, root, service, environment, kind)
	check.previous = i.evidence(previous, root, service, environment, kind)
	check.revision = selectionHash([]any{row, attempt, previous, check.active, check.successful, check.exclusive})
	pinned := findObject(items(payload["targets"]), "id", i.server)
	var pin sshTarget
	if json.Unmarshal([]byte(encode(pinned)), &pin) != nil || pin.Fingerprint == "" || pin.Nonce == "" {
		return check, nil
	}
	if pin.Socket == "" {
		pin.Socket = "/var/run/docker.sock"
	}
	targets, err := q.graphTargets([]string{i.server})
	if err != nil {
		var p *problem
		if errors.As(err, &p) && p.status == 400 {
			return check, nil
		}
		return check, err
	}
	if dockerEndpoint(pin) == dockerEndpoint(targets[0]) {
		check.target = targets[0]
	}
	return check, nil
}

// No result here changes a task state, clears a lock, or performs a retry.
func (s releaseInspection) observe(q *request) (release.LinkState, error) {
	var state release.LinkState
	ctx, cancel := context.WithTimeout(q.Context(), 30*time.Second)
	defer cancel()
	err := q.inspectOverSSH(ctx, s.target, func(ssh *transport.SSHClient) error {
		read := func() (release.LinkState, error) {
			raw, err := remoteLogCommand(ssh, s.probe)
			if err != nil {
				return release.LinkState{}, err
			}
			return release.ParseLinkState(s.root, raw)
		}
		first, err := read()
		if err != nil {
			return err
		}
		state = first
		if s.compose == "" {
			return nil
		}
		pin := s.attempt
		if first.Version != pin.key {
			pin = s.previous
		}
		if pin.key == "" || pin.key != first.Version {
			return errors.New("未找到匹配的发布证据")
		}
		engine, err := dockerendpoint.Open(s.target.Socket, ssh.DialContext)
		if err != nil {
			return err
		}
		defer engine.Close()
		if err = deliveryexec.CheckProjectRelease(ctx, engine, s.compose, state.Root+"/releases/"+pin.key, pin.compose); err != nil {
			return err
		}
		if after, err := read(); err != nil || after != first {
			return errors.New("核查期间发布位置发生变化")
		}
		return nil
	})
	return state, err
}

func (s releaseInspection) result(after releaseInspection, link release.LinkState, readErr error) object {
	out := object{"status": "UNKNOWN", "canReplan": false}
	if s.root == "" {
		out["reason"] = "缺少可核对的发布快照"
		return out
	}
	out["currentPath"] = s.root + "/current"
	if s.attempt.id != "" {
		out["releaseId"] = s.attempt.id
	}
	if s.previous.id != "" {
		out["previousReleaseId"] = s.previous.id
	}
	if s.target.ID == "" {
		out["reason"] = "服务器连接身份或凭据较原任务已变化"
		return out
	}
	if s.revision != after.revision || dockerEndpoint(s.target) != dockerEndpoint(after.target) {
		out["reason"] = "核查期间服务器身份或发布记录已变化"
		return out
	}
	active := ""
	switch {
	case readErr != nil || link.Version == "":
		out["reason"] = "未能核对发布链接、目录、锁或 Compose 容器身份"
		return out
	case link.Version == s.attempt.key:
		out["status"], active = "CURRENT", s.attempt.id
	case link.Version == s.previous.key:
		out["status"], active = "PREVIOUS", s.previous.id
	case link.Version == "NONE" && s.compose == "":
		out["status"] = "NO_ACTIVE_RELEASE"
	default:
		out["reason"] = "当前链接指向未确认的发布目录"
		return out
	}
	if active != "" {
		out["activeReleaseId"] = active
	}
	out["locksPresent"] = link.Held
	switch {
	case link.Held:
		out["reason"] = "检测到发布锁，本次只记录观测结果"
	case active != s.active || active != "" && !s.successful:
		out["reason"] = "远端发布与平台记录尚未一致，需要人工核对"
	case !s.exclusive:
		out["reason"] = "此目录还有其他发布记录，需要人工核对归属"
	case s.commands:
		out["reason"] = "当前链接已核对，请同时确认自定义发布命令和应用进程的状态"
	default:
		out["canReplan"] = true
	}
	return out
}

func (q *request) inspectGraphRelease() (any, error) {
	if _, err := q.body(); err != nil {
		return nil, err
	}
	ids := inspectionIDs{node: chi.URLParam(q.Request, "node")}
	var err error
	if ids.project, err = resourceParam(q, "project"); err != nil {
		return nil, err
	}
	if ids.run, err = resourceParam(q, "run"); err != nil {
		return nil, err
	}
	if ids.server, err = resourceParam(q, "server"); err != nil {
		return nil, err
	}
	if ids.node == "" || len(ids.node) > 128 {
		return nil, reject(400, "无效节点标识")
	}
	var before releaseInspection
	actor := q.user.ID
	_, err = readSnapshot(operator, func(snapshot *request) (any, error) {
		var err error
		before, err = ids.load(snapshot)
		return nil, err
	})(q)
	if err != nil {
		return nil, err
	}
	var state release.LinkState
	var readErr error
	if before.target.ID != "" {
		state, readErr = before.observe(q)
	}
	return q.write(operator, false, func(q *request) (any, error) {
		if q.user.ID != actor {
			return nil, reject(403, "核对操作人已变化")
		}
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		after, err := ids.load(q)
		if err != nil {
			return nil, err
		}
		if before.targetID != after.targetID {
			return nil, reject(409, "核查目标已变化")
		}
		out := before.result(after, state, readErr)
		out["serverId"], out["checkedAt"] = ids.server, now()
		err = q.audit("execution-flow.release.inspected", "execution-release-target", before.targetID, object{"runId": ids.run, "nodeId": ids.node, "inspection": out})
		return out, err
	})
}
