package control

import (
	"database/sql"
	"errors"
	"maps"

	"github.com/Yui100901/veyops/internal/graphdraft"
)

const unsupportedGraphCanvas = "执行图仅支持简化执行链，请使用 FLOW_V2 画布"

func graphValidationResponse(issues []object) object {
	result := make([]any, len(issues))
	for i, issue := range issues {
		result[i] = issue
	}
	return object{"issues": result}
}

// Malformed DTOs are HTTP errors. A well-formed, but not publishable, draft
// returns diagnostics that the editor can associate with the original nodes.
func (q *request) nativeGraphValidation(definition object) (object, error) {
	if err := graphdraft.ValidateDraftDTO(definition); err != nil {
		return nil, reject(400, err.Error())
	}
	if at(definition, "canvas", "model") != "FLOW_V2" {
		return graphValidationResponse([]object{{"message": unsupportedGraphCanvas}}), nil
	}
	def, issues, err := q.compileGraphCandidate(definition, true)
	if err != nil {
		return nil, err
	}
	if len(issues) == 0 {
		rules, err := q.rows("select flow_id from execution_graph_triggers where project_id=? and enabled=1 order by id", q.graphProject())
		if err != nil {
			return nil, err
		}
		for _, rule := range rules {
			id := field(rule, "flow_id")
			message := "独立模式暂不支持核验已启用的触发器，请在混合模式下校验并发布"
			if findObject(items(def["flows"]), "id", id) == nil {
				message = "已启用的触发器引用了当前画布中不存在的执行流"
			}
			issues = append(issues, object{"flowId": id, "nodeId": id, "message": message, "severity": "ERROR"})
		}
	}
	return graphValidationResponse(issues), nil
}

func (q *request) compileGraphCandidate(definition object, checkResources bool) (object, []object, error) {
	canvas, err := graphdraft.DraftFields(definition)
	if err != nil {
		return nil, graphdraft.PublicationIssues(err), nil
	}
	compiled, err := graphdraft.CompilePublication(canvas)
	if err != nil {
		return nil, graphdraft.PublicationIssues(err), nil
	}
	if !checkResources {
		return compiled, nil, nil
	}
	issues, err := q.graphValidationResources(compiled)
	return compiled, issues, err
}

func graphCandidateRejected(issue object) error {
	location := maps.Clone(issue)
	location["code"] = "CONFIGURATION"
	return &problem{status: 400, message: field(issue, "message"), planIssue: location}
}

// Only the editable canvas can produce a new projection. Never trust embedded
// flows, even in a saved version. The writer calls this inside its graph lock.
func (q *request) nativeGraphCandidate(row object, version int, checkResources bool) (object, error) {
	raw := field(row, "draft_json")
	if version > 0 {
		err := q.row("select definition_json from execution_graph_versions where graph_id=? and version=? and operation_plan_version_id is null", row["id"], version).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, reject(404, "执行图发布版本不存在")
		}
		if err != nil {
			return nil, err
		}
	}
	def, err := unmarshalGraph(raw)
	if err != nil {
		return nil, err
	}
	if at(def, "canvas", "model") != "FLOW_V2" {
		return nil, reject(400, unsupportedGraphCanvas)
	}
	if graphdraft.PresentStored(def) {
		return nil, graphCandidateRejected(object{"fieldSection": "execution", "message": "旧入口配置需要复核。请选择本流程唯一的执行服务器并保存草稿"})
	}
	compiled, issues, err := q.compileGraphCandidate(def, checkResources)
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		return nil, graphCandidateRejected(issues[0])
	}
	return compiled, nil
}
