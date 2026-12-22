package control

import (
	"fmt"
	"strings"

	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/go-chi/chi/v5"
)

const taskProjection = operationColumns + `,idempotency_key,release_approved_by,available_at`
const failedTaskStates = "'FAILED','PARTIAL_FAILED','TIMED_OUT','NEEDS_ATTENTION'"

func (q *request) recentTasks(limit int, failed bool) ([]object, error) {
	query := "select " + taskProjection + " from tasks where deleted_at is null"
	if failed {
		query += " and status in (" + failedTaskStates + ")"
	}
	rows, err := q.rows(query+" order by created_at desc,id desc limit ?", limit)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if err = q.describeTask(r, false); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func (q *request) taskList() (any, error) { return q.recentTasks(100, false) }

func (q *request) taskDetail() (any, error) {
	id := chi.URLParam(q.Request, "id")
	rows, err := q.rows("select "+taskProjection+" from tasks where id=? and deleted_at is null", id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "任务不存在")
	}
	err = q.describeTask(rows[0], true)
	return rows[0], err
}

func (q *request) describeTask(row object, detail bool) error {
	p, err := parseObject(row["payload_json"])
	if err != nil {
		return err
	}
	id := field(row, "id")
	nodeTaskMetadata(row, p)
	key := field(row, "idempotency_key")
	available, approved, owner := row["available_at"], row["release_approved_by"], row["lease_owner"]
	for _, k := range []string{"idempotency_key", "available_at", "release_approved_by"} {
		delete(row, k)
	}
	if _, err = presentOperation(row, p, false); err != nil {
		return err
	}
	if image := obj(p["imageOperation"]); image != nil {
		describeImageTask(row, image)
	}
	if rebuild := obj(p["imageRebuild"]); rebuild != nil {
		row["pipelineRunId"], row["executionMode"], row["deliveryStage"] = rebuild["runId"], "BUILD_ONLY", "BUILD"
	}
	pipe := obj(p["pipeline"])
	action := obj(p["simplifiedAction"])
	var gate object
	if row["type"] == "PIPELINE" {
		gate = obj(pipe["graphGate"])
		result := obj(row["result"])
		row["deploymentTaskId"], row["deploymentSkippedReason"] = result["deploymentTaskId"], result["deploymentSkippedReason"]
		row["sourceBuildTaskId"], row["pipelineRunId"], row["triggerType"] = pipe["sourceBuildTaskId"], pipe["runId"], firstValue(pipe["triggerType"], "MANUAL")
		row["executionMode"], row["deliveryStage"] = firstValue(pipe["mode"], "DEPLOY"), "DEPLOY"
		if pipe["mode"] == "BUILD_ONLY" {
			row["deliveryStage"] = "BUILD"
		}
		row["deployAfterBuild"] = pipe["deployAfterBuild"] == true
		if row["deployAfterBuild"] == true {
			row["executionMode"] = "DEPLOY"
		}
		row["approvalStatus"] = nil
		if approved != nil {
			row["approvalStatus"] = "APPROVED"
		} else if row["status"] == "PENDING" && available == int64(9007199254740991) {
			row["approvalStatus"] = "PENDING"
		}
		if nodes := items(at(pipe, "definition", "nodes")); detail && len(nodes) > 0 {
			public := make([]object, 0, len(nodes))
			for _, node := range nodes {
				v := obj(node)
				public = append(public, object{"id": v["id"], "type": v["type"], "name": v["name"]})
			}
			row["pipelineGraph"] = object{"buildLocation": at(pipe, "definition", "buildLocation"), "nodes": public}
		}
	}
	if run := firstValue(action["runId"], gate["runId"], at(pipe, "graph", "runId")); row["projectId"] != nil && run != nil {
		row["flowRunId"] = run
		if node := firstValue(action["nodeId"], gate["nodeId"]); node != nil {
			row["flowNodeId"] = node
		}
	}
	if !detail {
		return nil
	}
	if row["type"] == "NODE_ACTION" {
		targets, e := q.nodeTaskTargets(id)
		if e != nil {
			return e
		}
		row["nodeTargets"] = targets
		if at(p, "nodeAction", "policy", "strategy") == "BATCHED" {
			batches, e := q.nodeBatches(id)
			if e != nil {
				return e
			}
			row["nodeBatches"] = batches
		}
		if e = q.deviceTaskPermissions(row, targets); e != nil {
			return e
		}
		if row["status"] == "NEEDS_ATTENTION" {
			return nil
		}
	}
	if row["type"] == "COMMAND" && p["commandBatch"] != nil {
		batches, e := q.commandBatches(id)
		if e != nil {
			return e
		}
		row["nodeBatches"] = batches.details()
	}
	if row["type"] == "COMMAND" && reusableCommand(p) != "" {
		row["canReuseCommand"] = true
	}
	const graphKey = "execution-flow:"
	if row["flowRunId"] == nil && row["projectId"] != nil && row["type"] == "GRAPH_MODULE" && strings.HasPrefix(key, graphKey) {
		links, e := q.rows("select n.run_id,n.node_id from execution_node_runs n join execution_flow_runs r on r.id=n.run_id where n.id=? and n.task_id=? and r.project_id=?", strings.TrimSuffix(strings.TrimPrefix(key, graphKey), ":go-command-v1"), id, row["projectId"])
		if e != nil {
			return e
		}
		if len(links) > 0 {
			row["flowRunId"], row["flowNodeId"] = links[0]["run_id"], links[0]["node_id"]
		}
	}
	if terminalTask(field(row, "status")) && owner == nil && !strings.HasPrefix(key, graphKey) {
		var owned bool
		if err = q.row("select exists(select 1 from execution_flow_runs where task_id=? union all select 1 from execution_node_runs where task_id=?)", id, id).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			row["canDelete"] = true
		}
	}
	return nil
}

var taskImageLabels = map[string]string{"CREATE_CONTAINER": "创建容器", "UNTAG": "移除本地标签", "TAG": "添加本地标签", "PUSH": "推送仓库标签", "IMPORT": "导入镜像", "PULL": "拉取镜像", "DELETE": "删除镜像", "MIGRATE": "迁移镜像", "EXPORT": "导出镜像"}

func describeImageTask(task, image object) {
	label := taskImageLabels[field(image, "operation")]
	if label != "" {
		name := label + " · " + catalog.ImageLabel(field(image, "reference"), field(image, "imageId"))
		if count := len(items(at(image, "archive", "images"))); count > 1 {
			name += fmt.Sprintf(" 等 %d 个镜像", count)
		}
		task["name"] = name
	}
	summary := object{}
	for _, k := range []string{"operation", "reference", "imageId", "newReference", "archive", "destination", "directory"} {
		if v := image[k]; v != nil {
			summary[k] = v
		}
	}
	if container := obj(image["container"]); container != nil {
		summary["containerName"] = container["name"]
	}
	if source := obj(image["source"]); source != nil {
		summary["sourceServerName"], summary["sourceServerId"] = source["name"], source["id"]
		if image["destination"] == "DOWNLOAD" {
			summary["downloadUrl"] = prefix + "images/exports/" + field(task, "id") + "/" + field(source, "id")
		}
	}
	task["imageOperation"] = summary
}
