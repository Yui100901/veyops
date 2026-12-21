package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Yui100901/veyops/internal/runledger"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// An environment delegates registered artifact instances only. Never put a
// source host in its execution target list to make a version readable.
type artifactSourceRule struct {
	FlowID       string `json:"flowId"`
	DefinitionID string `json:"definitionId"`
	ServerID     string `json:"sourceServerId,omitempty"`
	SourceFlow   string `json:"sourceFlowId,omitempty"`
	Deliver      bool   `json:"deliver"`
}
type artifactSourcePolicy struct {
	Revision string               `json:"revision"`
	Rules    []artifactSourceRule `json:"rules"`
}

func (a *API) artifactSourceRoutes(r chi.Router) {
	a.route(r, "GET", "access/artifact-sources/{id}", 200, admin, readSnapshot(admin, func(q *request) (any, error) { return q.editSources(false) }))
	a.route(r, "PUT", "access/artifact-sources/{id}", 200, admin, func(q *request) (any, error) { return q.editSources(true) })
	a.route(r, "GET", "access/artifacts", 200, signed, signedSnapshot((*request).deliveryChoices))
}

func (q *request) deliveryPolicy(env string) (artifactSourcePolicy, error) {
	var p artifactSourcePolicy
	var raw string
	err := q.row("select value_json from system_settings where key=?", runledger.SourcePrefix+env).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return artifactSourcePolicy{Rules: []artifactSourceRule{}}, nil
	}
	if err != nil {
		return p, err
	}
	if json.Unmarshal([]byte(raw), &p) != nil || p.Revision == "" || p.Rules == nil {
		return p, reject(409, "产物来源授权不可用")
	}
	return p, nil
}

type deliverySelector struct {
	Parameter  string `json:"parameterId"`
	Definition string `json:"definitionId"`
	Name       string `json:"name"`
	Required   bool   `json:"required"`
	HasDefault bool   `json:"hasDefault"`
	Fixed      bool   `json:"fixed,omitempty"`
}

func deliverySelectors(start object, includeFixed bool) []deliverySelector {
	var out []deliverySelector
	for _, v := range items(start["artifacts"]) {
		e := obj(v)
		if e["source"] != "RUN_PARAMETER" && !(includeFixed && e["source"] == "FIXED") {
			continue
		}
		key, id := field(e, "key"), field(e, "artifactDefinitionId")
		name := "产物版本"
		if key == "" {
			key = id
		} else {
			name += " · " + key
		}
		out = append(out, deliverySelector{Parameter: "artifact:" + key, Definition: id, Name: name, Required: e["consumerNodeId"] == nil && e["defaultArtifactId"] == nil, HasDefault: e["defaultArtifactId"] != nil, Fixed: e["source"] == "FIXED"})
	}
	return out
}

func memberInputs(flow, start object) []deliverySelector {
	inputs := deliverySelectors(start, false)
	if runtime := catalogRuntime(flow); runtime["supportsWorkspaceInput"] == true {
		inputs = append(inputs, deliverySelector{Parameter: "workspaceArtifactId", Name: "历史工作区", Required: runtime["needsWorkspaceInput"] == true})
	}
	return inputs
}

func (q *request) editSources(save bool) (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	if save {
		if err = q.graphLock(); err != nil {
			return nil, err
		}
	}
	envs, err := q.releaseEnvironments()
	if err != nil {
		return nil, err
	}
	var env releaseEnvironment
	for _, e := range envs {
		if e.ID == id {
			env = e
		}
	}
	if env.ID == "" {
		return nil, reject(404, "发布环境不存在")
	}
	p, err := q.deliveryPolicy(id)
	if err != nil {
		return nil, err
	}
	graph, err := q.graphRowFor(env.ProjectID)
	if err != nil {
		return nil, err
	}
	version, _ := graph["publishedVersion"].(int64)
	choices := []object{}
	for _, fid := range env.FlowIDs {
		pub, e := q.currentRunPublication(graphStart{project: env.ProjectID, flowID: fid, version: version, defaults: true}, false)
		if e != nil {
			var problem *problem
			if errors.As(e, &problem) && problem.status < 500 {
				continue
			}
			return nil, e
		}
		start := obj(findObject(items(pub.flow["nodes"]), "type", "START")["start"])
		for _, input := range deliverySelectors(start, true) {
			choices = append(choices, object{"flowId": fid, "definitionId": input.Definition})
		}
	}
	if !save {
		defs, err := q.rows("select id,name,slug,kind from project_artifact_definitions where project_id=? order by name,id", env.ProjectID)
		if err != nil {
			return nil, err
		}
		return object{"revision": p.Revision, "environmentRevision": env.Revision, "version": version, "rules": p.Rules, "inputs": choices, "definitions": defs}, nil
	}
	b, err := q.body("revision", "environmentRevision", "version", "rules")
	if err != nil {
		return nil, err
	}
	if b["revision"] != p.Revision || b["environmentRevision"] != env.Revision || b["version"] != float64(version) {
		return nil, reject(409, "产物来源、环境或发布版本已变化，请重新核对")
	}
	var next artifactSourcePolicy
	if json.Unmarshal(q.raw, &next) != nil || next.Rules == nil || len(next.Rules) > 100 {
		return nil, reject(400, "产物来源授权无效")
	}
	seen := map[artifactSourceRule]bool{}
	for i, r := range next.Rules {
		if !known(obj(items(b["rules"])[i]), "flowId", "definitionId", "sourceFlowId", "sourceServerId", "deliver") || r.SourceFlow == "" && r.ServerID == "" || !slices.ContainsFunc(choices, func(c object) bool { return c["flowId"] == r.FlowID && c["definitionId"] == r.DefinitionID }) {
			return nil, reject(400, "请选择当前环境入口声明的产物以及来源服务器或构建入口")
		}
		if r.ServerID != "" {
			var ok bool
			if !buildFilterID(r.ServerID) || q.row("select exists(select 1 from servers where id=? and is_active=1)", r.ServerID).Scan(&ok) != nil || !ok {
				return nil, reject(400, "来源服务器不可用")
			}
		}
		if r.SourceFlow != "" {
			pub, e := q.currentRunPublication(graphStart{project: env.ProjectID, flowID: r.SourceFlow, version: version, defaults: true}, false)
			if e != nil || findObject(items(at(findObject(items(pub.flow["nodes"]), "type", "END"), "finish", "artifacts")), "artifactDefinitionId", r.DefinitionID) == nil {
				return nil, reject(400, "上游构建入口必须登记同一产物定义")
			}
		}
		r.Deliver = false
		if seen[r] {
			return nil, reject(400, "产物来源重复")
		}
		seen[r] = true
	}
	next.Revision = uuid.NewString()
	if err = q.storeResourceRecord(runledger.SourcePrefix+id, next); err != nil {
		return nil, err
	}
	return next, q.audit("access.artifact-sources.update", "release-environment", id, object{"projectId": env.ProjectID, "revision": next.Revision, "rules": next.Rules})
}

// A rule for a definition replaces the legacy same-environment default for
// that input. Multiple source constraints in one rule must all match.
func (p artifactSourcePolicy) access(scope resourceScope, env releaseEnvironment, flow, def, server, sourceFlow string) (read, deliver bool) {
	if !scope.Restricted {
		return true, true
	}
	configured := false
	for _, r := range p.Rules {
		if r.FlowID != flow || r.DefinitionID != def {
			continue
		}
		configured = true
		if server == "" || r.ServerID != "" && server != r.ServerID || r.SourceFlow != "" && sourceFlow != r.SourceFlow || r.ServerID == "" && r.SourceFlow == "" {
			continue
		}
		read = true
		deliver = deliver || r.Deliver
	}
	if configured {
		return read, deliver
	}
	same := server != "" && slices.Contains(env.ServerIDs, server) && slices.Contains(scope.ServerIDs, server)
	return same, same
}

// Re-read the physical instance and its producing run before a network
// probe. The declared alias or a logical group alone never grants access.
func (q *request) checkDelivery(pins *needGraphArtifacts, env releaseEnvironment, scope resourceScope, flow string, p artifactSourcePolicy) error {
	if pins == nil || !scope.Restricted {
		return nil
	}
	for index, ev := range pins.selection.Checks {
		if index >= len(pins.params) || pins.params[index] == "workspaceArtifactId" {
			if err := scopedArtifactAccess(&needGraphArtifacts{selection: artifactSelection{Checks: []artifactEvidence{ev}}}, env, scope); err != nil {
				return err
			}
			continue
		}
		server := field(ev.Row, "server_id")
		denied := reject(403, "产物版本不在本入口的交付授权范围内")
		if server == "" || ev.Row["project_id"] != env.ProjectID || ev.Physical["serverId"] != server || ev.Host.ID != "" && ev.Host.ID != server {
			return denied
		}
		var definition, producer, status, verification string
		err := q.row(`select coalesce(a.artifact_definition_id,''),coalesce(r.flow_id,''),coalesce(r.status,''),coalesce(a.verification_status,'NOT_CHECKED') from artifacts a
    left join execution_flow_runs r on r.id=a.graph_run_id and r.project_id=a.project_id and r.execution_server_id=a.server_id and r.deleted_at is null
    where a.id=? and a.project_id=? and a.server_id=? and a.temporary_root_id is null`, ev.Row["id"], env.ProjectID, server).Scan(&definition, &producer, &status, &verification)
		if errors.Is(err, sql.ErrNoRows) {
			return denied
		}
		if err != nil {
			return err
		}
		_, ok := p.access(scope, env, flow, definition, server, producer)
		if !ok {
			return denied
		}
		if status != "SUCCESS" && (!slices.Contains(env.ServerIDs, server) || !slices.Contains(scope.ServerIDs, server)) || verification != "AVAILABLE" && verification != "NOT_CHECKED" {
			return reject(409, "来源构建未成功或实物校验异常，请重新核对")
		}
	}
	return nil
}
