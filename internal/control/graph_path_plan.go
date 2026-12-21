package control

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/taskworker"
)

type graphPathPlan struct {
	Defaulted map[string]bool
	Inputs    []taskworker.GraphInput
	Outputs   []taskworker.GraphPath
	Images    []taskworker.GraphImage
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
		return d, name, nil
	}
	if !d.Valid() || !artifactSlug.MatchString(d.Name) {
		return d, "", reject(400, "请在项目产物定义中填写有效的工作区相对路径")
	}
	return d, name, nil
}

// Freeze all path entries inside the publication snapshot. No SSH connection
// is opened while holding the project lock or streaming a batch preview.
func (q *request) graphPathBindings(in graphStart, flow, config, end, env object) (*graphPathPlan, error) {
	inputs, outputs := items(config["artifacts"]), items(end["artifacts"])
	parameters := obj(in.inputs["parameters"])
	if config["artifacts"] != nil && inputs == nil || end["artifacts"] != nil && outputs == nil || len(inputs) > 20 || len(outputs) > 20 {
		return nil, reject(400, "产物列表无效")
	}
	inputs, err := graphadvance.ActiveInputs(flow, inputs, obj(env["variables"]), in.inputs["value"])
	if err != nil {
		return nil, reject(400, "请核对产物版本的使用节点和条件")
	}
	ap := &graphPathPlan{Defaulted: map[string]bool{}}
	used, aliases, seen := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, raw := range inputs {
		entry := obj(raw)
		if !known(entry, "key", "artifactDefinitionId", "source", "artifactId", "consumerNodeId", "defaultArtifactId") {
			return nil, controlRunUnavailable()
		}
		d, name, err := q.graphPathDefinition(in.project, field(entry, "artifactDefinitionId"))
		if err != nil {
			return nil, err
		}
		if !d.ValidInput() {
			return nil, reject(400, "产物定义无效")
		}
		suffix := artifactEnvKey(d.Name)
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
			if d.Kind == "DOCKER_IMAGE" {
				out := findObject(outputs, "artifactDefinitionId", d.ID)
				v.BuildNodeID = field(out, "buildNodeId")
			}
			if entry["artifactId"] != nil {
				return nil, reject(400, "当前工作区输入不能指定历史版本")
			}
		case "RUN_PARAMETER", "FIXED", "UPSTREAM":
			id := field(entry, "artifactId")
			if v.Source == "UPSTREAM" {
				if in.triggerType != "UPSTREAM" || in.upstreamFlow == "" || entry["artifactId"] != nil {
					return nil, reject(400, "此输入只能由关联的上游成功事件提供")
				}
				v.SourceFlow = in.upstreamFlow
				if d.Kind == "DOCKER_IMAGE" {
					v.Pull, err = q.graphOutputRegistry(in.upstreamOutputs[d.ID], d.Name)
					if err != nil {
						return nil, err
					}
				}
				if in.gitValidation {
					break
				}
				if !buildFilterID(in.upstreamRun) {
					return nil, reject(409, "缺少可核验的上游执行记录")
				}
				v.SourceRunID = in.upstreamRun
				id, err = q.graphUpstreamInstance(in, d)
				if err != nil {
					return nil, err
				}
			}
			if v.Source == "RUN_PARAMETER" {
				if entry["artifactId"] != nil {
					return nil, reject(400, "运行参数与固定版本不能同时指定")
				}
				id = field(parameters, param)
				if id == "" {
					id = field(entry, "defaultArtifactId")
					ap.Defaulted[param] = true
				}
				used[param] = true
			}
			if id == "" {
				return nil, &problem{status: 400, message: "请选择产物版本", planIssue: object{"code": "ARTIFACT", "parameterId": param, "nodeId": in.flowID, "flowId": in.flowID, "message": "请选择产物版本"}}
			}
			instance, p, hash, err := taskworker.ResolveGraphInput(q.Context(), q.tx, q.api.Vault, in.project, d, id)
			if err != nil {
				return nil, reject(409, "所选产物不属于当前项目、版本不可用或缺少可验证的目标机副本")
			}
			reader, pin, err := taskworker.GraphRelayPin(q.Context(), q.tx, p.ServerID, in.triggerType != "")
			if err != nil || reader.HostKeyFingerprint != p.HostKey {
				return nil, reject(409, "请重新核对产物来源服务器的身份、凭据和自动执行授权")
			}
			v.ArtifactID, v.Fingerprint, v.ServerID, v.HostKey, v.SourcePin = instance, hash, p.ServerID, p.HostKey, pin
			if d.Kind == "DOCKER_IMAGE" {
				v.ImageReference = p.ImageReference
				if v.Source != "UPSTREAM" && p.Published != nil {
					// A removed or changed registry may still have a verified
					// source engine. A registry change never redirects the pull.
					pin, _, e := q.graphRegistry(p.Published.RegistryID, p.Published.Repository())
					if e == nil && p.Published.Matches(pin) {
						v.Pull = &pin
					}
				}
			}
		default:
			return nil, controlRunUnavailable()
		}
		ap.Inputs = append(ap.Inputs, v)
	}
	for key := range parameters {
		if key != "workspaceArtifactId" && !strings.HasPrefix(key, "input:") && !used[key] {
			return nil, reject(400, "运行参数必须由流程入口声明")
		}
	}
	for _, raw := range outputs {
		entry := obj(raw)
		if !known(entry, "artifactDefinitionId", "buildNodeId", "pushRegistryId", "pushRepository") {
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
		if d.Kind == "DOCKER_IMAGE" {
			image := taskworker.GraphImage{ID: d.ID, DefinitionID: d.ID, Revision: d.Revision, Name: d.Name, Source: "WORKSPACE"}
			if entry["buildNodeId"] != nil {
				image.Source, image.BuildNodeID = "BUILT_IN", field(entry, "buildNodeId")
			}
			image.Push, err = q.graphOutputRegistry(entry, d.Name)
			if err != nil {
				return nil, err
			}
			if !image.Valid() {
				return nil, reject(400, "镜像产物名称或关联构建节点无效")
			}
			ap.Images = append(ap.Images, image)
			continue
		}
		if entry["buildNodeId"] != nil || entry["pushRegistryId"] != nil || entry["pushRepository"] != nil {
			return nil, reject(400, "仅镜像产物可关联 Docker 构建节点和推送仓库")
		}
		ap.Outputs = append(ap.Outputs, d)
	}
	if len(ap.Inputs)+len(ap.Outputs)+len(ap.Images) == 0 {
		return nil, nil
	}
	return ap, nil
}

func (ap *graphPathPlan) bind(plan, target, end object) error {
	if ap == nil {
		return nil
	}
	for _, v := range ap.Inputs {
		if v.Source == "UPSTREAM" && v.ArtifactID == "" {
			plan["sourceValidationOnly"] = true
		} else if v.Source != "CURRENT" && v.ServerID == target["id"] && v.HostKey != target["hostKeyFingerprint"] {
			return reject(409, "当前服务器没有所选版本的已确认副本")
		}
		item, err := parseObject(encode(v))
		if err != nil {
			return err
		}
		if ap.Defaulted[v.Parameter] {
			item["usedDefault"] = true
		}
		plan["artifactInputs"] = append(items(plan["artifactInputs"]), item)
	}
	if len(ap.Outputs)+len(ap.Images) > 0 {
		finish := obj(plan["finish"])
		finish["artifacts"] = end["artifacts"]
		for _, image := range ap.Images {
			item, err := parseObject(encode(image))
			if err != nil {
				return err
			}
			finish["images"] = append(items(finish["images"]), item)
		}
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
		out = append(out, selectFields(obj(v), "key", "parameterId", "environmentVariable", "legacyEnvironmentVariable", "artifactDefinitionId", "kind", "name", "source", "artifactId", "sourceRunId", "usedDefault"))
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
	if in.triggerType != "" && !source.ManagerArchive {
		_, pin, err := taskworker.GraphRelayPin(q.Context(), q.tx, source.ServerID, true)
		if err != nil || pin != source.SourcePin {
			return nil, issue(409, "请重新核对历史工作区来源服务器的身份、凭据和自动执行授权")
		}
	}
	return parseObject(encode(source))
}

// Resolve precisely one persistent instance from the successful run identified
// by the scheduler. No API body or webhook field can select an upstream run.
func (q *request) graphUpstreamInstance(in graphStart, d taskworker.GraphPath) (string, error) {
	rows, err := q.rows(`select a.id from artifacts a join execution_flow_runs r on r.id=a.graph_run_id and r.project_id=a.project_id
 where r.project_id=? and r.flow_id=? and r.id=? and r.status='SUCCESS' and r.deleted_at is null
 and a.artifact_definition_id=? and a.artifact_kind=? and a.lifecycle_state='ACTIVE' and a.temporary_root_id is null
 and a.pruned_at is null and a.archive_deleted_at is null limit 2`, in.project, in.upstreamFlow, in.upstreamRun, d.ID, d.Kind)
	if err != nil {
		return "", err
	}
	if len(rows) != 1 {
		return "", reject(409, "上游执行未成功或没有唯一可用的同项目产物")
	}
	return field(rows[0], "id"), nil
}

// Rule approval freezes the producer and the definition. Each actual run
// additionally freezes its own immutable upstream instance and fingerprint.
func graphTriggerInputBindings(value any) any {
	inputs := items(value)
	if len(inputs) == 0 {
		return value
	}
	result := make([]any, 0, len(inputs))
	for _, raw := range inputs {
		entry := obj(raw)
		if entry["source"] == "UPSTREAM" {
			raw = selectFields(entry, "artifactDefinitionId", "key", "name", "kind", "source", "parameterId", "environmentVariable", "legacyEnvironmentVariable", "relativePath", "slug", "revision", "sourceFlowId", "pull")
		}
		result = append(result, raw)
	}
	return result
}
