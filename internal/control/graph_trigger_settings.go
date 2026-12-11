package control

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"

	"github.com/google/uuid"
)

// Version zero selects an unpublished draft. Retired versions can still own a
// disabled webhook whose managed credential needs rotation.
func (q *request) triggerDefinition(project string, version int64, allowRetired bool) (object, error) {
	var raw string
	query := "select draft_json from execution_graphs where project_id=?"
	args := []any{project}
	if version != 0 {
		query = "select v.definition_json from execution_graph_versions v join execution_graphs g on g.id=v.graph_id where g.project_id=? and v.version=? and v.operation_plan_version_id is null"
		if !allowRetired {
			query += " and v.retired_at is null"
		}
		args = append(args, version)
	}
	err := q.row(query, args...).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return unmarshalGraph(raw)
}
func triggerFlow(def object, id string) (object, error) {
	flow := findObject(items(def["flows"]), "id", id)
	if flow == nil {
		return nil, reject(404, "该版本中不存在选中的执行流")
	}
	if flow["model"] != "FLOW_V2" || at(def, "canvas", "model") != "FLOW_V2" {
		return nil, reject(409, "此触发器使用旧版编排，请改用已发布的简化执行链")
	}
	return flow, nil
}
func (q *request) graphTriggers() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	if err = q.project(project); err != nil {
		return nil, err
	}
	rows, err := q.rows(`select id,name,kind,flow_id as "flowId",version,enabled,next_at as "nextAt",config_json,source_checked_at,source_error from execution_graph_triggers where project_id=? order by created_at,id`, project)
	if err != nil {
		return nil, err
	}
	definitions := map[int64]object{}
	for _, row := range rows {
		cfg, err := parseObject(row["config_json"])
		if err != nil {
			return nil, err
		}
		v := row["version"].(int64)
		if cfg["unpublished"] == true {
			v = 0
			row["version"] = nil
		}
		for _, k := range []string{"inputValue", "cron", "timeZone", "credentialId", "upstreamFlowId", "upstreamStatus", "parameterMappings", "repositoryId", "sourceId", "refPrefix", "cronMode", "buildOnFirstObservation", "webhookProtocol", "ref"} {
			if x, ok := cfg[k]; ok {
				row[k] = x
			}
		}
		isWebhook := row["kind"] == "WEBHOOK"
		if isWebhook {
			row["receivePath"] = "/api/v1/graph-webhooks/" + field(row, "id")
		}
		if cfg["cronMode"] == "POLL" || isWebhook && (field(cfg, "sourceId") != "" || cfg["webhookProtocol"] == "GITEA" || cfg["webhookProtocol"] == "BEARER") {
			def, ok := definitions[v]
			if !ok {
				def, err = q.triggerDefinition(project, v, false)
				if err != nil {
					return nil, err
				}
				definitions[v] = def
			}
			obs := object{}
			if flow, e := triggerFlow(def, field(row, "flowId")); e == nil {
				if err = q.observeTriggerSource(obs, flow, cfg, project); err != nil {
					return nil, err
				}
			}
			if row["source_checked_at"] != nil {
				obs["lastCheckedAt"] = row["source_checked_at"]
			}
			if s := field(row, "source_error"); s != "" {
				obs["error"] = s
			}
			for _, k := range []string{"resolvedRepositoryId", "resolvedRef"} {
				if obs[k] != nil {
					row[k] = obs[k]
				}
			}
			row["observation"] = obs
		}
		row["enabled"] = row["enabled"] == int64(1)
		delete(row, "config_json")
		delete(row, "source_checked_at")
		delete(row, "source_error")
	}
	return rows, nil
}
func (q *request) observeTriggerSource(obs, flow, cfg object, project string) error {
	nodes := items(flow["nodes"])
	if findObject(nodes, "type", "CHECKOUT") == nil && findObject(nodes, "operation", "CHECKOUT") == nil {
		return nil
	}
	start := findObject(nodes, "type", "START")
	sources := items(at(start, "start", "sources"))
	var source object
	if id := field(cfg, "sourceId"); id != "" {
		source = findObject(sources, "id", id)
	} else if len(sources) == 1 {
		source = obj(sources[0])
	}
	repo := field(source, "repositoryId")
	if repo == "" || (field(cfg, "repositoryId") != "" && cfg["repositoryId"] != repo) {
		return nil
	}
	var branch string
	err := q.row("select coalesce(default_branch,'') from repositories where id=? and project_id=? and archived_at is null", repo, project).Scan(&branch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if ref := obj(source["ref"]); ref != nil {
		if ref["kind"] != "BRANCH" {
			return nil
		}
		branch = field(ref, "value")
	}
	ref := "refs/heads/" + branch
	if !validRef(branch) || (field(cfg, "ref") != "" && cfg["ref"] != ref) {
		return nil
	}
	obs["resolvedRepositoryId"], obs["resolvedRef"] = repo, ref
	if source["id"] != nil {
		obs["resolvedSourceId"] = source["id"]
	}
	var sha string
	var checked int64
	err = q.row("select commit_sha,last_checked_at from execution_graph_source_observations where project_id=? and flow_id=? and repository_id=? and ref=?", project, flow["id"], repo, ref).Scan(&sha, &checked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		obs["commitSha"], obs["lastCheckedAt"] = sha, checked
	}
	return err
}

func (q *request) rotateGraphSecret() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	id, err := resourceParam(q, "trigger")
	if err != nil {
		return nil, err
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	if err = q.project(project); err != nil {
		return nil, err
	}
	var version int64
	var name, flowID, raw string
	query := "select name,flow_id,version,config_json from execution_graph_triggers where id=? and project_id=? and kind='WEBHOOK'"
	if q.api.Database.Dialect == "postgres" {
		query += " for update"
	}
	err = q.row(query, id, project).Scan(&name, &flowID, &version, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "Webhook 规则不存在")
	}
	if err != nil {
		return nil, err
	}
	cfg, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, errors.New("invalid webhook configuration")
	}
	if cfg["unpublished"] == true {
		version = 0
	}
	def, err := q.triggerDefinition(project, version, true)
	if err != nil {
		return nil, err
	}
	if _, err = triggerFlow(def, flowID); err != nil {
		return nil, err
	}
	if q.api.Vault == nil {
		return nil, reject(503, "凭据加密服务不可用")
	}
	var bytes [32]byte
	rand.Read(bytes[:])
	secret := base64.RawURLEncoding.EncodeToString(bytes[:])
	sealed, err := q.api.Vault.Seal(map[string]string{"value": secret})
	if err != nil {
		return nil, err
	}
	stamp := now()
	credential := ""
	if managed := field(cfg, "credentialId"); cfg["generatedCredential"] == true && managed != "" {
		err = q.row("update credentials set ciphertext=?,nonce=?,auth_tag=?,key_version='v1',updated_at=? where id=? and type='CUSTOM_SECRET' and status='ACTIVE' returning id", sealed.Ciphertext, sealed.Nonce, sealed.Tag, stamp, managed).Scan(&credential)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if credential == "" {
		credential = uuid.NewString()
		_, err = q.exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,'CUSTOM_SECRET',?,?,?,?,?,?)", credential, "Webhook · "+name, sealed.Ciphertext, sealed.Nonce, sealed.Tag, q.user.ID, stamp, stamp)
		if err != nil {
			return nil, err
		}
	}
	cfg["revision"], cfg["credentialId"], cfg["credentialNonce"], cfg["generatedCredential"] = uuid.NewString(), credential, sealed.Nonce, true
	if _, err = q.exec("update execution_graph_triggers set config_json=?,updated_at=? where id=?", encode(cfg), stamp, id); err != nil {
		return nil, err
	}
	if err = q.audit("execution-graph.trigger.rotate-secret", "execution-graph-trigger", id, object{"projectId": project}); err != nil {
		return nil, err
	}
	return object{"secret": secret, "receivePath": "/api/v1/graph-webhooks/" + id}, nil
}
