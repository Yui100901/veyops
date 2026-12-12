package control

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/taskworker"
)

type graphPathPlan struct {
	Inputs  []taskworker.GraphInput
	Outputs []taskworker.GraphPath
}

var graphInputKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func (q *request) graphPathDefinition(project, id string) (taskworker.GraphPath, string, error) {
	var d taskworker.GraphPath
	var name string
	err := q.row(`select id,slug,kind,coalesce(relative_path,'.'),updated_at,name from project_artifact_definitions where project_id=? and id=?`, project, id).Scan(
		&d.ID, &d.Name, &d.Kind, &d.RelativePath, &d.Revision, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return d, "", reject(400, "项目产物定义不存在")
	}
	if err != nil {
		return d, "", err
	}
	if d.Kind == "DOCKER_IMAGE" {
		return d, "", controlRunUnavailable()
	}
	if !d.Valid() || !artifactSlug.MatchString(d.Name) {
		return d, "", reject(400, "请在项目产物定义中填写有效的工作区相对路径")
	}
	return d, name, nil
}

// Freeze all path entries inside the publication snapshot. No SSH connection
// is opened while holding the project lock or streaming a batch preview.
func (q *request) graphPathBindings(in graphStart, config, end object) (*graphPathPlan, error) {
	inputs, outputs := items(config["artifacts"]), items(end["artifacts"])
	parameters := obj(in.inputs["parameters"])
	if config["artifacts"] != nil && inputs == nil || end["artifacts"] != nil && outputs == nil || len(inputs) > 20 || len(outputs) > 20 {
		return nil, reject(400, "产物列表无效")
	}
	ap := &graphPathPlan{}
	used, aliases, seen := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, raw := range inputs {
		entry := obj(raw)
		if !known(entry, "key", "artifactDefinitionId", "source", "artifactId") {
			return nil, controlRunUnavailable()
		}
		d, name, err := q.graphPathDefinition(in.project, field(entry, "artifactDefinitionId"))
		if err != nil {
			return nil, err
		}
		suffix := artifactEnvSeparators.ReplaceAllString(strings.ToUpper(d.Name), "_")
		key, param := suffix, "artifact:"+d.ID
		if entry["key"] != nil {
			key = field(entry, "key")
			if !graphInputKey.MatchString(key) {
				return nil, reject(400, "产物变量名无效")
			}
			param = "artifact:" + key
		}
		v := taskworker.GraphInput{DefinitionID: d.ID, Slug: d.Name, Revision: d.Revision, Kind: d.Kind, RelativePath: d.RelativePath,
			Key: key, Parameter: param, Name: name, Variable: "VEYOPS_ARTIFACT_" + suffix, Source: field(entry, "source")}
		if key != suffix {
			v.Alias = "VEYOPS_ARTIFACT_" + key
		}
		for _, variable := range []string{v.Variable, v.Alias} {
			if variable == "" {
				continue
			}
			if aliases[variable] {
				return nil, reject(400, "产物环境变量重复，请检查产物定义和变量名")
			}
			aliases[variable] = true
		}
		if entry["source"] == nil {
			v.Source = "CURRENT"
		}
		switch v.Source {
		case "CURRENT":
			if entry["artifactId"] != nil {
				return nil, reject(400, "当前工作区输入不能指定历史版本")
			}
		case "RUN_PARAMETER", "FIXED":
			id := field(entry, "artifactId")
			if v.Source == "RUN_PARAMETER" {
				if entry["artifactId"] != nil {
					return nil, reject(400, "运行参数与固定版本不能同时指定")
				}
				id = field(parameters, param)
				used[param] = true
			}
			if id == "" {
				return nil, &problem{status: 400, message: "请选择产物版本", planIssue: object{"code": "ARTIFACT", "parameterId": param, "nodeId": in.flowID, "flowId": in.flowID, "message": "请选择产物版本"}}
			}
			instance, p, hash, err := taskworker.ResolveGraphPath(q.Context(), q.tx, q.api.Vault, in.project, d, id)
			if err != nil {
				return nil, reject(409, "所选产物不属于当前项目、版本不可用或缺少可验证的目标机副本")
			}
			v.ArtifactID, v.Fingerprint, v.ServerID, v.HostKey = instance, hash, p.ServerID, p.HostKey
		default:
			return nil, controlRunUnavailable()
		}
		ap.Inputs = append(ap.Inputs, v)
	}
	for key := range parameters {
		if key != "workspaceArtifactId" && !used[key] {
			return nil, reject(400, "运行参数必须由流程入口声明")
		}
	}
	for _, raw := range outputs {
		entry := obj(raw)
		if !known(entry, "artifactDefinitionId") {
			return nil, controlRunUnavailable()
		}
		d, _, err := q.graphPathDefinition(in.project, field(entry, "artifactDefinitionId"))
		if err != nil {
			return nil, err
		}
		if seen[d.ID] {
			return nil, reject(400, "结束节点不能重复登记同一产物")
		}
		seen[d.ID] = true
		ap.Outputs = append(ap.Outputs, d)
	}
	if len(ap.Inputs)+len(ap.Outputs) == 0 {
		return nil, nil
	}
	return ap, nil
}

func (ap *graphPathPlan) bind(plan, target, end object) error {
	if ap == nil {
		return nil
	}
	for _, v := range ap.Inputs {
		if v.Source != "CURRENT" && (v.ServerID != target["id"] || v.HostKey != target["hostKeyFingerprint"]) {
			return reject(409, "当前服务器没有所选版本的已确认副本")
		}
		item, err := parseObject(encode(v))
		if err != nil {
			return err
		}
		plan["artifactInputs"] = append(items(plan["artifactInputs"]), item)
	}
	if len(ap.Outputs) > 0 {
		finish := obj(plan["finish"])
		finish["artifacts"] = end["artifacts"]
		for _, d := range ap.Outputs {
			item, err := parseObject(encode(d))
			if err != nil {
				return err
			}
			plan["pathArtifacts"] = append(items(plan["pathArtifacts"]), item)
			finish["pathArtifactDefinitionIds"] = append(items(finish["pathArtifactDefinitionIds"]), d.ID)
		}
	}
	return nil
}

func publicGraphInputPaths(simple object) {
	entries := items(simple["artifactInputs"])
	if len(entries) == 0 {
		return
	}
	out := make([]any, 0, len(entries))
	for _, v := range entries {
		out = append(out, selectFields(obj(v), "key", "parameterId", "environmentVariable", "legacyEnvironmentVariable", "artifactDefinitionId", "kind", "name", "source", "artifactId"))
	}
	simple["artifactInputs"] = out
}

// Match the entry advertised by the project catalog. Supplying a directory
// replaces source collection for this run, including all Git network lookups.
func (q *request) graphWorkspacePlan(in graphStart, flow object) (object, error) {
	runtime := catalogRuntime(flow)
	id := field(obj(in.inputs["parameters"]), "workspaceArtifactId")
	issue := func(status int, message string) error {
		return &problem{status: status, message: message, planIssue: object{"code": "ARTIFACT", "parameterId": "workspaceArtifactId", "fieldId": "workspaceArtifactId", "nodeId": in.flowID, "flowId": in.flowID, "message": message}}
	}
	if id == "" {
		if runtime["needsWorkspaceInput"] == true {
			return nil, issue(400, "请选择当前项目的历史执行目录")
		}
		return nil, nil
	}
	if runtime["supportsWorkspaceInput"] != true || in.gitEvent != nil {
		return nil, issue(400, "此入口不能使用历史目录")
	}
	source, _, err := taskworker.GraphWorkspaceVersion(q.Context(), q.tx, q.api.Vault, in.project, id)
	if err != nil {
		return nil, issue(409, "所选目录不是当前项目成功运行产生的可复用工作区")
	}
	return parseObject(encode(source))
}
