package control

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

type teamHistoryQuery struct {
	id, project, environment, flow, server, search, cursor, filter, status string
	ids                                                                    []string
	limit                                                                  int
}

func (q *request) teamHistoryPage() (any, error) {
	p := q.URL.Query()
	h := teamHistoryQuery{id: chi.URLParam(q.Request, "id"), project: p.Get("projectId"), environment: p.Get("environmentId"), flow: p.Get("flowId"), server: p.Get("serverId"), search: strings.TrimSpace(p.Get("q")), cursor: p.Get("cursor"), filter: p.Get("filter"), status: p.Get("status"), limit: 30}
	for _, id := range []string{h.project, h.environment, h.server, h.id} {
		if id != "" && !buildFilterID(id) {
			return nil, reject(400, "无效的资源编号")
		}
	}
	if h.flow != "" && !flowPath.MatchString(h.flow) || h.search != "" && !validText(h.search, 1, 120) {
		return nil, reject(400, "入口或检索条件无效")
	}
	if p.Has("limit") {
		n, err := strconv.Atoi(p.Get("limit"))
		if err != nil || n < 1 || n > 100 {
			return nil, reject(400, "无效的分页大小")
		}
		h.limit = n
	}
	a, err := q.teamHistoryAccess()
	if err != nil {
		return nil, err
	}
	rows, next, err := q.teamHistoryRows(a, h)
	if err != nil {
		return nil, err
	}
	if h.id != "" {
		if len(rows) == 0 {
			return nil, reject(404, "运行不存在或无权查看")
		}
		return rows[0], nil
	}
	return object{"items": rows, "nextCursor": next}, nil
}

func (q *request) teamHistoryRows(a teamHistoryAccess, h teamHistoryQuery) ([]object, any, error) {
	visibility, args := q.teamHistoryFilter(a, h.environment)
	sqlText := `select r.id,r.project_id as "projectId",p.name as "projectName",r.flow_id as "flowId",r.flow_name as "flowName",r.version,
 r.status,r.execution_server_id as "serverId",s.name as "serverName",r.created_at as "createdAt",r.finished_at as "finishedAt",
 r.created_by as actor,u.username,coalesce(r.trigger_type,case when r.parent_run_id is null then 'MANUAL' else 'FLOW_CALL' end) as "triggerType",
 r.inputs_json,r.execution_admitted_at,m.batch_id,m.attempt,e.event_key,e.id as "eventId"
 from execution_flow_runs r join projects p on p.id=r.project_id and p.deleted_at is null
 left join servers s on s.id=r.execution_server_id left join users u on u.id=r.created_by
 left join release_batch_members m on m.run_id=r.id
 left join execution_graph_trigger_events e on e.id=` + q.teamHistoryValue("trigger.eventId") + ` and e.flow_id=r.flow_id
 where r.deleted_at is null and ` + visibility + ` and p.id<>?`
	args = append(args, systemProject)
	for _, cond := range [][2]string{{"r.id", h.id}, {"r.flow_id", h.flow}, {"r.project_id", h.project}, {"r.execution_server_id", h.server}, {"r.status", h.status}} {
		if cond[1] != "" {
			sqlText += " and " + cond[0] + "=?"
			args = append(args, cond[1])
		}
	}
	if len(h.ids) > 0 {
		sqlText += " and r.id in (" + q.listParam() + ")"
		args = append(args, encode(h.ids))
	}
	switch h.filter {
	case "":
	case "CURRENT", "VERIFIED":
		col := "applied"
		if h.filter == "VERIFIED" {
			col = "verified"
		}
		prop := func(k string) string {
			if q.api.Database.Dialect == "postgres" {
				return "(value_json::jsonb->>'" + k + "')"
			}
			return "json_extract(value_json,'$." + k + "')"
		}
		sqlText += " and r.id in (select " + prop(col) + " from system_settings where key like 'deployment-target:%'"
		if h.filter == "CURRENT" {
			sqlText += " and " + prop("owner") + " is null"
		}
		sqlText += ")"
	case "FAILED":
		sqlText += " and r.status in ('FAILED','PARTIAL_FAILED','NEEDS_ATTENTION','TIMED_OUT')"
	case "PENDING":
		sqlText += " and r.status in ('QUEUED','PENDING','RUNNING','WAITING','CANCEL_REQUESTED')"
	default:
		return nil, nil, reject(400, "未知的历史筛选项")
	}
	if h.cursor != "" {
		stamp, id, ok := strings.Cut(h.cursor, ":")
		t, e := strconv.ParseInt(stamp, 10, 64)
		if e != nil || !ok || t < 0 || !buildFilterID(id) {
			return nil, nil, reject(400, "无效的运行游标")
		}
		sqlText += " and (r.created_at<? or (r.created_at=? and r.id<?))"
		args = append(args, t, t, id)
	}
	if h.search != "" {
		columns := []string{"p.name", "r.flow_name", "r.id", "e.event_key", "e.id", "u.username", "s.name", q.teamHistoryValue("runNumber"), q.teamHistoryValue("trigger.commitSha"), q.teamHistoryValue("trigger.ref"), q.teamHistoryValue("deploymentFence.approval")}
		for i, v := range columns {
			columns[i] = "coalesce(cast(" + v + " as text),'')"
		}
		term := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(h.search)) + "%"
		sqlText += " and (lower(" + strings.Join(columns, "||' '||") + ") like ? escape '!' or exists (select 1 from artifacts ar left join artifact_sources src on src.artifact_id=ar.id where ar.project_id=r.project_id and ar.graph_run_id=r.id and lower(ar.id||' '||coalesce(src.commit_sha,'')||' '||coalesce(src.git_ref,'')) like ? escape '!')"
		// Manual runs may have no output artifact; only search checked-out
		// refs and commits, never arbitrary inputs or the serialized plan.
		sources := `exists(select 1 from json_each(r.inputs_json,'$.simplified.sources') x where lower(coalesce(json_extract(x.value,'$.source.commitSha'),'')||' '||coalesce(json_extract(x.value,'$.source.ref'),'')) like ? escape '!')`
		if q.api.Database.Dialect == "postgres" {
			sources = `exists(select 1 from jsonb_array_elements(case when jsonb_typeof(r.inputs_json::jsonb#>'{simplified,sources}')='array' then r.inputs_json::jsonb#>'{simplified,sources}' else '[]'::jsonb end) x where lower(coalesce(x.value#>>'{source,commitSha}','')||' '||coalesce(x.value#>>'{source,ref}','')) like ? escape '!')`
		}
		sqlText += " or " + sources
		args = append(args, term, term, term)
		// Cross-provider deduplication can associate a later delivery with
		// the same run as a poll. Keep the run's own visibility predicate.
		if deliveryKey.MatchString(h.search) {
			sqlText += ` or exists (select 1 from execution_graph_trigger_events d
 join execution_graph_triggers t on t.id=d.trigger_id and t.project_id=r.project_id
 where d.duplicate_of=e.id and d.flow_id=r.flow_id and (d.event_key=? or d.id=?))`
			args = append(args, h.search, h.search)
		}
		sqlText += ")"
	}
	rows, err := q.rows(sqlText+" order by r.created_at desc,r.id desc limit ?", append(args, h.limit+1)...)
	if err != nil {
		return nil, nil, err
	}
	var next any
	if len(rows) > h.limit {
		rows = rows[:h.limit]
		last := rows[h.limit-1]
		next = fmt.Sprintf("%v:%s", last["createdAt"], last["id"])
	}
	out := make([]object, 0, len(rows))
	byID := map[string]object{}
	ids := []string{}
	for _, row := range rows {
		id := field(row, "id")
		item, err := q.teamHistorySummary(a, row, h.environment)
		if err != nil {
			return nil, nil, err
		}
		if h.id != "" {
			input, err := parseObject(row["inputs_json"])
			if err != nil {
				return nil, nil, err
			}
			if err := q.entryEvidence(item, id, input, row["execution_admitted_at"]); err != nil {
				return nil, nil, err
			}
		}
		byID[id] = item
		ids = append(ids, id)
		out = append(out, item)
	}
	if len(ids) > 0 {
		if err = q.teamHistoryEvidence(byID, ids, h.id != ""); err != nil {
			return nil, nil, err
		}
	}
	return out, next, nil
}

func (q *request) teamHistorySummary(a teamHistoryAccess, row object, env string) (object, error) {
	item := selectFields(row, "id", "projectId", "projectName", "flowId", "flowName", "serverId", "serverName", "version", "status", "createdAt", "finishedAt", "triggerType", "username", "attempt", "eventId")
	for _, key := range []string{"projectName", "flowName", "serverName", "username"} {
		if value, ok := item[key].(string); ok {
			item[key] = teamHistoryLabel(value)
		}
	}
	snapshot, err := parseObject(row["inputs_json"])
	if err != nil {
		return nil, err
	}
	if number, ok := snapshot["runNumber"].(float64); ok && number > 0 {
		item["runNumber"] = number
	}
	id := field(row, "id")
	if key := field(row, "event_key"); key != "" {
		item["deliveryId"] = teamHistoryLabel(key)
	}
	if row["batch_id"] != nil {
		item["batch"] = true
	}
	if !a.scope.Restricted {
		item["batchId"] = row["batch_id"]
	}
	if stamp, ok := row["finishedAt"].(int64); ok {
		if start, ok := row["createdAt"].(int64); ok && stamp >= start {
			item["durationMs"] = stamp - start
		}
	}
	if tag := field(snapshot, "resourceEnvironmentId"); tag != "" {
		env = tag
	}
	for _, e := range a.catalog.Environments {
		if e.ProjectID != row["projectId"] || !slices.Contains(e.FlowIDs, field(row, "flowId")) || !slices.Contains(e.ServerIDs, field(row, "serverId")) {
			continue
		}
		if e.ID == env {
			item["environmentId"], item["environmentName"] = e.ID, teamHistoryLabel(e.Name)
			break
		}
	}
	simple := obj(snapshot["simplified"])
	for _, src := range items(simple["sources"]) {
		teamAddHistorySource(item, obj(at(src, "source")))
	}
	if source := teamAddHistorySource(item, obj(snapshot["trigger"])); source != nil {
		source["triggered"] = true
	}
	if fence := obj(snapshot["deploymentFence"]); fence != nil {
		result, err := q.deploymentResult(id, field(row, "status"), field(fence, "key"), field(fence, "verification"))
		if err != nil {
			return nil, err
		}
		item["deployment"] = result
		if approved := field(fence, "approval"); buildFilterID(approved) {
			item["approvalId"] = approved
		}
	}
	item["artifacts"] = []any{}
	for _, v := range items(simple["artifactInputs"]) {
		if aid := field(obj(v), "artifactId"); buildFilterID(aid) {
			artifact := object{"id": aid, "kind": field(obj(v), "kind"), "name": teamHistoryLabel(field(obj(v), "name")), "input": true}
			if hash := field(obj(v), "fingerprint"); planHash.MatchString(hash) {
				artifact["fingerprint"] = hash
			}
			item["artifacts"] = append(items(item["artifacts"]), artifact)
		}
	}
	return item, nil
}
