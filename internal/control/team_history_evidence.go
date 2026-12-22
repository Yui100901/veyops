package control

import (
	"fmt"
	"strings"
)

// Logs, script text, task payloads, raw errors and arbitrary output values
// never enter this projection. The role receiving this view may not read
// any logs or machines associated with the underlying job.
func teamHistoryLabel(value string) string {
	if value == "" {
		return ""
	}
	if !validText(value, 1, 160) || strings.ContainsAny(value, "\r\n\x00`$<>|;&") || strings.Contains(value, "://") || secretAssignment.MatchString(value) || redactLogText(value, nil) != value {
		return "已隐藏"
	}
	return value
}

func teamAddHistorySource(item, source object) object {
	sha := field(source, "commitSha")
	if !objectID.MatchString(sha) {
		return nil
	}
	ref := teamHistoryLabel(field(source, "ref"))
	if ref == sha {
		ref = ""
	}
	for _, v := range items(item["sources"]) {
		if at(v, "commitSha") == sha && at(v, "ref") == ref {
			return obj(v)
		}
	}
	entry := object{"commitSha": sha, "ref": ref}
	item["sources"] = append(items(item["sources"]), entry)
	return entry
}

func (q *request) teamHistoryEvidence(byID map[string]object, ids []string, detail bool) error {
	nodes, err := q.rows(`select n.run_id,n.node_id as "nodeId",n.node_type as type,n.name,n.position,n.status,
 n.started_at as "startedAt",n.finished_at as "finishedAt",
 x.step_key as phase,x.exit_code,tt.result_json
 from execution_node_runs n join execution_flow_runs r on r.id=n.run_id
 left join task_targets tt on tt.task_id=n.task_id and tt.server_id=r.execution_server_id
 left join task_steps x on x.id=(select step.id from task_steps step where step.task_id=n.task_id and step.status in ('FAILED','TIMED_OUT','NEEDS_ATTENTION') order by step.step_order desc,step.started_at desc,step.id limit 1)
 where n.run_id in (`+q.listParam()+`) order by n.run_id,n.position`, encode(ids))
	if err != nil {
		return err
	}
	for _, n := range nodes {
		item := byID[field(n, "run_id")]
		if item == nil {
			continue
		}
		node := selectFields(n, "nodeId", "type", "position", "status", "startedAt", "finishedAt")
		node["name"] = teamHistoryLabel(field(n, "name"))
		if summary := teamHistoryFailure(n); summary != "" {
			if exit, ok := n["exit_code"].(int64); ok && exit > 0 && exit <= 255 {
				summary += fmt.Sprintf(" 退出码 %d。", exit)
			}
			node["summary"] = summary
			old := obj(item["failure"])
			previous, _ := old["finishedAt"].(int64)
			stamp, _ := n["finishedAt"].(int64)
			if old == nil || stamp > 0 && (previous == 0 || stamp < previous) {
				item["failure"] = node
			}
		}
		if detail {
			item["nodes"] = append(items(item["nodes"]), node)
		}
	}
	outputs, err := q.rows(`select a.graph_run_id,a.project_id,a.id,d.name,a.artifact_kind as kind,a.checksum,a.image_digest,a.lifecycle_state,
 a.pruned_at,a.archive_deleted_at,a.verification_status from artifacts a
 join project_artifact_definitions d on a.artifact_definition_id=d.id and a.project_id=d.project_id
 where a.temporary_root_id is null and a.graph_run_id in (`+q.listParam()+`) order by a.graph_run_id,a.created_at,a.id`, encode(ids))
	if err != nil {
		return err
	}
	for _, row := range outputs {
		item := byID[field(row, "graph_run_id")]
		if item == nil || item["projectId"] != row["project_id"] {
			continue
		}
		artifact := selectFields(row, "id", "kind")
		artifact["name"] = teamHistoryLabel(field(row, "name"))
		if row["pruned_at"] != nil || row["archive_deleted_at"] != nil || row["lifecycle_state"] != "ACTIVE" {
			artifact["unavailable"] = true
		}
		if digest, ok := firstValue(row["checksum"], row["image_digest"]).(string); ok && planHash.MatchString(strings.TrimPrefix(digest, "sha256:")) {
			artifact["digest"] = digest
		}
		item["artifacts"] = append(items(item["artifacts"]), artifact)
	}
	return nil
}
func teamHistoryFailure(n object) string {
	switch n["status"] {
	case "NEEDS_ATTENTION":
		return "执行结果无法确认，请先核对目标状态。"
	case "TIMED_OUT":
		return "步骤超过时限，请核对目标状态和步骤超时设置。"
	case "CANCELLED":
		return "该步骤已取消。"
	case "PARTIAL_FAILED":
		return "部分目标未完成，请逐个核对。"
	case "FAILED":
	default:
		return ""
	}
	outcome, _ := parseObject(n["result_json"])
	switch outcome["sshFailure"] {
	case "AUTHENTICATION":
		return "目标身份核对或身份验证失败。"
	case "CONNECTION":
		return "未能连接到目标。"
	}
	if n["phase"] == "materialize" {
		return "准备输入产物失败，请核对来源授权、实物和摘要。"
	}
	if n["phase"] == "cleanup" {
		return "工作区清理失败，请核对现场。"
	}
	switch n["type"] {
	case "CHECKOUT":
		return "检出失败，请核对代码来源、提交和访问权限。"
	case "BUILD":
		return "构建失败，请核对工具链和构建输入。"
	case "CHECK":
		return "检查未通过，请核对业务响应和退出状态。"
	case "SHELL":
		return "命令执行失败，请核对目标状态和退出码。"
	case "END":
		return "收尾步骤失败，请核对产物登记和工作区。"
	case "SOURCE_REVIEW", "APPROVAL":
		return "审核步骤未通过。"
	}
	return "步骤执行失败，请联系管理员核对审计记录。"
}
