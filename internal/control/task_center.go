package control

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Page small index rows before fetching task payloads and per-run information.
// A node's initial snapshot can outlive its link after the action task replaces it.
const taskCenterEntries = `with entries as (
	select t.id,t.name,t.status,t.created_at,0 as kind from tasks t
	where t.deleted_at is null
	and not exists (select 1 from execution_node_runs n where n.task_id=t.id)
	and not exists (select 1 from execution_flow_runs r where r.task_id=t.id)
	and not (t.task_type='GRAPH_MODULE' and coalesce(t.idempotency_key,'') like 'execution-flow:%:snapshot'
		and exists (select 1 from execution_node_runs n join execution_flow_runs r on r.id=n.run_id
			where n.id=replace(substr(t.idempotency_key,length('execution-flow:')+1),':snapshot','') and r.project_id=t.project_id))
	union all
	select id,flow_name,status,created_at,1 from execution_flow_runs
	where deleted_at is null and parent_run_id is null
), page as (select * from entries where `

const taskCenterDetails = ` order by created_at desc,id desc,kind desc limit ?)
	select page.*,coalesce(t.task_type,'EXECUTION_FLOW') as type,coalesce(t.project_id,r.project_id) as "projectId",
	p.name as "projectName",coalesce(t.created_by,r.created_by) as "createdBy",
	coalesce(t.started_at,(select min(n.started_at) from execution_node_runs n where n.run_id=r.id)) as "startedAt",
	coalesce(t.finished_at,r.finished_at) as "finishedAt",r.id as "flowRunId",r.flow_id as "flowId",
	r.version,b.batch_id as "batchId",t.payload_json,
	case when t.task_type='PIPELINE' and t.release_approved_by is not null then 'APPROVED'
	     when t.task_type='PIPELINE' and t.status='PENDING' and t.available_at=9007199254740991 then 'PENDING' end as "approvalStatus"
	from page left join tasks t on page.kind=0 and t.id=page.id
	left join execution_flow_runs r on page.kind=1 and r.id=page.id
	left join projects p on p.id=coalesce(t.project_id,r.project_id)
	left join release_batch_members b on b.run_id=r.id
	order by page.created_at desc,page.id desc,page.kind desc`

func taskCenter(q *request) (any, error) {
	params := q.URL.Query()
	where := []string{"1=1"}
	var args []any
	switch params.Get("status") {
	case "", "ALL":
	case "ACTIVE":
		where = append(where, "status in ('PENDING','QUEUED','RUNNING','WAITING','CANCEL_REQUESTED')")
	case "FAILED":
		where = append(where, "status in ('FAILED','PARTIAL_FAILED','TIMED_OUT','NEEDS_ATTENTION')")
	case "SUCCESS":
		where = append(where, "status='SUCCESS'")
	default:
		return nil, reject(400, "无效任务状态筛选")
	}
	if term := strings.TrimSpace(params.Get("q")); term != "" {
		if utf8.RuneCountInString(term) > 160 {
			return nil, reject(400, "任务搜索词过长")
		}
		where = append(where, "lower(name) like lower(?) escape '!'")
		args = append(args, "%"+strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(term)+"%")
	}
	type cursor struct {
		CreatedAt *int64 `json:"createdAt"`
		ID        string `json:"id"`
		Kind      *int   `json:"kind"`
	}
	if token := params.Get("before"); token != "" {
		if len(token) > 256 {
			return nil, reject(400, "任务列表分页位置无效")
		}
		var c cursor
		data, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || json.Unmarshal(data, &c) != nil || c.CreatedAt == nil || *c.CreatedAt < 0 ||
			!validText(c.ID, 1, 128) || c.Kind == nil || (*c.Kind != 0 && *c.Kind != 1) {
			return nil, reject(400, "任务列表分页位置无效")
		}
		where = append(where, "(created_at,id,kind)<(?,?,?)")
		args = append(args, *c.CreatedAt, c.ID, *c.Kind)
	}
	limit := 100
	if params.Has("limit") {
		var err error
		limit, err = strconv.Atoi(params.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return nil, reject(400, "任务列表每页须为 1 到 100 项")
		}
	}
	rows, err := q.rows(taskCenterEntries+strings.Join(where, " and ")+taskCenterDetails, append(args, limit+1)...)
	if err != nil {
		return nil, err
	}
	var next any
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		data, err := json.Marshal(object{"createdAt": last["created_at"], "id": last["id"], "kind": last["kind"]})
		if err != nil {
			return nil, err
		}
		next = base64.RawURLEncoding.EncodeToString(data)
	}
	for _, row := range rows {
		row["createdAt"] = row["created_at"]
		delete(row, "created_at")
		delete(row, "kind")
		payload, err := parseObject(row["payload_json"])
		if err != nil {
			return nil, err
		}
		delete(row, "payload_json")
		nodeTaskMetadata(row, payload)
		if payload["interactive"] == true {
			row["interactive"] = true
		}
		if image := obj(payload["imageOperation"]); len(image) > 0 {
			row["imageOperation"] = object{"operation": image["operation"], "reference": image["reference"], "imageId": image["imageId"], "sourceServerName": at(image, "source", "name")}
		}
		if row["type"] == "PIPELINE" {
			mode := at(payload, "pipeline", "mode")
			row["executionMode"] = mode
			row["deployAfterBuild"] = at(payload, "pipeline", "deployAfterBuild")
			if mode == "BUILD_ONLY" {
				row["deliveryStage"] = "BUILD"
			}
		}
	}
	return object{"items": rows, "nextBefore": next}, nil
}
