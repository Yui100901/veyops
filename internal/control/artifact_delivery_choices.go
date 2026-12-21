package control

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/runledger"
)

// Scope the query before applying the cursor. The result contains a
// version receipt, never raw physical_json, scripts or a source host grant.
func (q *request) deliveryChoices() (any, error) {
	query := q.URL.Query()
	eid, flowID, serverID, param := query.Get("environmentId"), query.Get("flowId"), query.Get("serverId"), query.Get("parameterId")
	version, err := strconv.ParseInt(query.Get("version"), 10, 64)
	if err != nil || version < 1 || !buildFilterID(eid) || !flowPath.MatchString(flowID) || !buildFilterID(serverID) {
		return nil, reject(400, "请先选择环境、入口和执行服务器")
	}
	scope, err := q.resourceScopeFor(q.user.ID)
	if err != nil {
		return nil, err
	}
	c, err := q.resourceCatalog(scope)
	if err != nil {
		return nil, err
	}
	var env releaseEnvironment
	for _, e := range c.Environments {
		if e.ID == eid && slices.Contains(e.ServerIDs, serverID) && slices.Contains(e.FlowIDs, flowID) {
			env = e
		}
	}
	if env.ID == "" {
		return nil, reject(403, "没有此环境、入口和目标的查看权限")
	}
	pub, err := q.currentRunPublication(graphStart{project: env.ProjectID, flowID: flowID, version: version, defaults: true}, false)
	if err != nil {
		return nil, err
	}
	fixed := frozenServerIDs(pub.flow, nil)
	if len(fixed) > 0 && (len(fixed) != 1 || fixed[0] != serverID) {
		return nil, reject(403, "请选择入口绑定的执行目标")
	}
	start := obj(at(findObject(items(pub.flow["nodes"]), "type", "START"), "start"))
	def := ""
	workspace := false
	for _, s := range memberInputs(pub.flow, start) {
		if s.Parameter == param {
			workspace = param == "workspaceArtifactId"
			def = s.Definition
		}
	}
	if def == "" && !workspace {
		return nil, reject(400, "当前入口未声明所选产物")
	}
	grant, err := q.deliveryPolicy(eid)
	if err != nil {
		return nil, err
	}
	if workspace {
		grant.Rules = nil
	}
	key := deploymentKey(env.ProjectID, &controlRunPlan{server: serverID, snapshot: object{"simplified": object{"deployment": start["deployment"], "serviceId": at(start, "release", "serviceId")}}})
	state, err := runledger.Read(q.Context(), q.db(), key)
	if err != nil {
		return nil, err
	}
	current, verified, err := q.deployedArtifacts(env.ProjectID, serverID, state)
	if err != nil {
		return nil, err
	}
	limit := 30
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return nil, reject(400, "无效的分页大小")
		}
	}
	sqlText := `select a.id,a.created_at as "createdAt",a.server_id,a.artifact_kind,a.storage_type,a.graph_run_id,a.artifact_type,a.temporary_root_id,a.artifact_kind as kind,a.source_commit as "commitSha",
   a.checksum,a.image_digest,a.physical_json,a.verified_at as "verifiedAt",coalesce(a.verification_status,'NOT_CHECKED') as verification,
   a.lifecycle_state,a.pruned_at,a.archive_deleted_at,d.name,d.slug,
   r.flow_id,r.flow_name as "flowName",r.id as "runId",r.status,r.status as run_status,r.version,r.inputs_json,
   s.is_active,s.host_key_fingerprint,c.status as credential_status,
   (select x.commit_sha from artifact_sources x where x.artifact_id=a.id order by x.position limit 1) as first_commit
 from artifacts a left join project_artifact_definitions d on d.id=a.artifact_definition_id and d.project_id=a.project_id
 left join execution_flow_runs r on r.id=a.graph_run_id and r.project_id=a.project_id and r.execution_server_id=a.server_id and r.deleted_at is null
 left join servers s on s.id=a.server_id left join credentials c on c.id=s.credential_id
 where a.project_id=? and a.temporary_root_id is null`
	args := []any{env.ProjectID}
	if workspace {
		sqlText += " and a.artifact_kind='DIRECTORY' and r.status='SUCCESS' and (d.relative_path='.' or a.artifact_definition_id is null)"
	} else {
		sqlText += " and a.artifact_definition_id=? and d.id is not null"
		args = append(args, def)
	}
	if scope.Restricted {
		var matches []string
		for _, r := range grant.Rules {
			if r.FlowID != flowID || r.DefinitionID != def {
				continue
			}
			var conditions []string
			if r.ServerID != "" {
				conditions = append(conditions, "a.server_id=?")
				args = append(args, r.ServerID)
			}
			if r.SourceFlow != "" {
				conditions = append(conditions, "r.flow_id=?")
				args = append(args, r.SourceFlow)
			}
			if len(conditions) == 0 {
				return nil, reject(403, "来源授权无效")
			}
			matches = append(matches, "("+strings.Join(conditions, " and ")+")")
		}
		if len(matches) == 0 {
			matches = []string{"a.server_id in (" + q.listParam() + ")"}
			args = append(args, encode(resourceIntersection(scope.ServerIDs, env.ServerIDs)))
		}
		sqlText += " and (" + strings.Join(matches, " or ") + ")"
	}
	if cursor := query.Get("cursor"); cursor != "" {
		stamp, id, ok := strings.Cut(cursor, ":")
		t, e := strconv.ParseInt(stamp, 10, 64)
		if !ok || e != nil || t < 0 || !buildFilterID(id) {
			return nil, reject(400, "无效的版本游标")
		}
		sqlText += " and (a.created_at<? or (a.created_at=? and a.id<?))"
		args = append(args, t, t, id)
	}
	if term := strings.TrimSpace(query.Get("q")); term != "" {
		if !validText(term, 1, 100) {
			return nil, reject(400, "搜索条件过长")
		}
		number := "cast(json_extract(r.inputs_json,'$.runNumber') as text)"
		if q.api.Database.Dialect == "postgres" {
			number = "r.inputs_json::jsonb->>'runNumber'"
		}
		sqlText += ` and lower(coalesce(` + number + `,'')||' '||a.id||' '||coalesce(r.flow_name,'')||' '||coalesce(r.id,'')||' '||coalesce(a.source_commit,'')||' '||coalesce((select x.commit_sha from artifact_sources x where x.artifact_id=a.id order by x.position limit 1),'')||' '||coalesce(a.checksum,'')||' '||coalesce(a.image_digest,'')) like ? escape '!'`
		args = append(args, "%"+strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(term))+"%")
	}
	switch query.Get("filter") {
	case "":
	case "AVAILABLE":
		sqlText += " and s.is_active=1 and c.status='ACTIVE' and a.lifecycle_state='ACTIVE' and a.pruned_at is null and a.archive_deleted_at is null and a.physical_json is not null and coalesce(a.verification_status,'NOT_CHECKED') in ('AVAILABLE','NOT_CHECKED')"
	case "CURRENT", "VERIFIED":
		ids := current
		if query.Get("filter") == "VERIFIED" {
			ids = verified
		}
		sqlText += " and a.id in (" + q.listParam() + ")"
		args = append(args, encode(ids))
	default:
		return nil, reject(400, "版本筛选条件无效")
	}
	rows, err := q.rows(sqlText+" order by a.created_at desc,a.id desc limit ?", append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	var next any
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next = fmt.Sprintf("%v:%s", last["createdAt"], last["id"])
	}
	out := []object{}
	for _, row := range rows {
		id, host := field(row, "id"), field(row, "server_id")
		read, deliver := grant.access(scope, env, flowID, def, host, field(row, "flow_id"))
		if !read {
			continue
		}
		item := selectFields(row, "id", "createdAt", "kind", "verifiedAt", "verification", "name", "slug", "runId", "flowName", "version")
		if workspace {
			item["name"] = "历史工作区"
		}
		if raw := field(row, "inputs_json"); raw != "" {
			snapshot, _ := parseObject(raw)
			if n, ok := snapshot["runNumber"].(float64); ok && n > 0 {
				item["runNumber"] = n
			}
		}
		physical, _ := parseObject(row["physical_json"])
		digest := firstValue(row["checksum"], row["image_digest"], physical["sha256"], physical["imageId"])
		if hash, ok := digest.(string); ok && planHash.MatchString(strings.TrimPrefix(hash, "sha256:")) {
			item["digest"] = hash
		}
		if sha, ok := firstValue(row["commitSha"], row["first_commit"]).(string); ok && objectID.MatchString(sha) {
			item["commitSha"] = sha
		}
		item["current"], item["verified"] = slices.Contains(current, id), slices.Contains(verified, id)
		switch {
		case !deliver || q.user.Role == "VIEWER" || scope.Restricted && !slices.Contains(scope.RunEnvironmentIDs, eid):
			item["reason"] = "仅授权查看版本信息"
		case row["lifecycle_state"] != "ACTIVE" || row["pruned_at"] != nil || row["archive_deleted_at"] != nil:
			item["reason"] = "产物已清理或正在清理"
		case workspace && !catalogWorkspace(row, physical):
			item["reason"] = "不是完整的可复用工作区"
		case row["status"] != "SUCCESS" && scope.Restricted && (!slices.Contains(env.ServerIDs, host) || !slices.Contains(scope.ServerIDs, host)):
			item["reason"] = "来源构建未成功或已移除"
		case physical == nil || physical["serverId"] != host || row["is_active"] != int64(1) || row["credential_status"] != "ACTIVE" || physical["hostKeyFingerprint"] != row["host_key_fingerprint"]:
			item["reason"] = "来源实例或主机身份不可用"
		case row["verification"] != "AVAILABLE" && row["verification"] != "NOT_CHECKED":
			item["reason"] = "实物校验异常，请先复核"
		}
		if query.Get("filter") != "AVAILABLE" || item["reason"] == nil {
			out = append(out, item)
		}
	}
	return object{"items": out, "nextCursor": next, "unknown": state.Unknown}, nil
}

// The target ledger stores the applying run, never an inferred latest build.
func (q *request) deployedArtifacts(project, server string, state runledger.State) ([]string, []string, error) {
	lookup := func(run string) ([]string, error) {
		ids := []string{}
		if run == "" {
			return ids, nil
		}
		var raw string
		err := q.row("select inputs_json from execution_flow_runs where id=? and project_id=? and execution_server_id=? and deleted_at is null", run, project, server).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return ids, nil
		}
		if err != nil {
			return nil, err
		}
		snapshot, err := parseObject(raw)
		if err != nil {
			return nil, err
		}
		for _, v := range items(at(snapshot, "simplified", "artifactInputs")) {
			if id := field(obj(v), "artifactId"); id != "" {
				ids = append(ids, id)
			}
		}
		outputs, err := q.rows("select id from artifacts where graph_run_id=? and project_id=? and server_id=? and artifact_definition_id is not null and temporary_root_id is null", run, project, server)
		if err != nil {
			return nil, err
		}
		for _, v := range outputs {
			ids = append(ids, field(v, "id"))
		}
		return ids, nil
	}
	applied := state.Applied
	if state.Unknown || state.Owner != "" {
		applied = ""
	}
	current, err := lookup(applied)
	if err != nil {
		return nil, nil, err
	}
	if applied == state.Verified {
		return current, current, nil
	}
	verified, err := lookup(state.Verified)
	return current, verified, err
}
