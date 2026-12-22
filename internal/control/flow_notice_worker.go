package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

const (
	flowNoticePrefix  = "flow-result:"
	flowNoticeMembers = "flow-notice:members:"
	flowNoticeDone    = "flow-notice:done:"
)

type flowNoticeMember struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type flowIncident struct {
	At           int64  `json:"at"`
	Failure      string `json:"failure,omitempty"`
	Verification bool   `json:"verification,omitempty"`
}

// Both the notification worker and retention use the same eligibility
// window so that a delayed sweep cannot lose a pending result.
func (q *request) flowSubscriptionWindows() (map[string]int64, error) {
	subscribers, err := q.rows(`select s.value_json from system_settings s join users u on s.key=?||u.id where u.status='ACTIVE'`, flowSubscriptionPrefix)
	if err != nil {
		return nil, err
	}
	windows := map[string]int64{}
	for _, user := range subscribers {
		var subs []flowSubscription
		if err = json.Unmarshal([]byte(field(user, "value_json")), &subs); err != nil {
			return nil, err
		}
		for _, s := range subs {
			if first, ok := windows[s.Project]; !ok || s.Since < first {
				windows[s.Project] = s.Since
			}
		}
	}
	return windows, nil
}

// The terminal run, not each GRAPH_MODULE task, is the durable source. A
// manual retry is a new run. Original batch members share one result, as
// do all the targets in a single automatic delivery. Never notify for an
// approval or a submitted/partly running group.
func (q *request) pendingFlowResults() ([]object, error) {
	windows, err := q.flowSubscriptionWindows()
	if err != nil || len(windows) == 0 {
		return nil, err
	}
	projects := make([]string, 0, len(windows))
	var first int64
	for project, since := range windows {
		if len(projects) == 0 || since < first {
			first = since
		}
		projects = append(projects, project)
	}
	aggregate := "json_group_array(r.id)"
	if q.api.Database.Dialect == "postgres" {
		aggregate = "json_agg(r.id)::text"
	}
	return q.rows(`select coalesce(m.batch_id,l.event_id,r.id) as batch,r.project_id,r.flow_id,
		max(r.finished_at) as stamp, `+aggregate+` as ids
		from execution_flow_runs r join projects p on p.id=r.project_id and p.deleted_at is null
		left join release_batch_members m on m.run_id=r.id and m.attempt=1
		left join execution_graph_trigger_event_runs l on l.run_id=r.id
		where r.deleted_at is null and r.parent_run_id is null and r.project_id<>? and r.project_id in (`+q.listParam()+`)
		and not exists(select 1 from system_settings d where d.key=?||coalesce(m.batch_id,l.event_id,r.id))
		group by coalesce(m.batch_id,l.event_id,r.id),r.project_id,r.flow_id
		having max(r.finished_at)>=? and count(*)=count(case when r.status in ('SUCCESS','CANCELLED',`+failedTaskStates+`) then r.finished_at end)
		order by stamp,max(r.created_at),batch limit 25`, systemProject, encode(projects), flowNoticeDone, first)
}

// A failure rolls back only this delivery. The worker can retry it on the
// next sweep or after a restart without resubmitting any part of the graph.
func (a *API) FlowNoticeSweep(owner failureOwner) func(context.Context, int64) error {
	return func(ctx context.Context, at int64) error {
		q := a.recoveryRequest(ctx)
		groups, err := q.pendingFlowResults()
		if err != nil {
			return err
		}
		for _, group := range groups {
			_, err = q.jobTransaction(func() (any, error) {
				if err := owner(ctx, q.tx); err != nil {
					return nil, err
				}
				key := flowNoticeDone + field(group, "batch")
				result, err := q.exec("insert into system_settings(key,value_json,updated_at) values(?,'{}',?) on conflict(key) do nothing", key, at)
				if err != nil {
					return nil, err
				}
				if n, err := result.RowsAffected(); err != nil || n == 0 {
					return nil, err
				}
				users, err := q.rows(`select u.id,u.role,s.value_json from system_settings s join users u on s.key=?||u.id where u.status='ACTIVE' order by u.id`, flowSubscriptionPrefix)
				if err != nil {
					return nil, err
				}
				var ids []string
				if err = json.Unmarshal([]byte(field(group, "ids")), &ids); err != nil {
					return nil, err
				}
				for _, user := range users {
					var settings []flowSubscription
					if err = json.Unmarshal([]byte(field(user, "value_json")), &settings); err != nil {
						return nil, err
					}
					s := matchingFlowSubscription(settings, field(group, "project_id"), field(group, "flow_id"))
					if s.Mode == "" || s.Since > group["stamp"].(int64) {
						continue
					}
					view := *q
					view.user = User{ID: field(user, "id"), Role: field(user, "role")}
					if err = view.deliverFlowResult(s, field(group, "batch"), ids); err != nil {
						return nil, err
					}
				}
				return nil, nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func flowResultState(run object) (string, bool) {
	failure := obj(run["failure"])
	deployment, _ := run["deployment"].(*deploymentResult)
	switch {
	case deployment != nil && deployment.Verification == "FAILED":
		return "业务检查失败", true
	case run["status"] == "TIMED_OUT" || failure["status"] == "TIMED_OUT":
		return "运行超时", true
	case run["status"] == "CANCELLED":
		return "已取消", false
	case run["status"] == "NEEDS_ATTENTION" || deployment != nil && deployment.Unknown:
		return "结果待核查", true
	case run["status"] == "PARTIAL_FAILED":
		return "部分目标失败", true
	case run["status"] == "SUCCESS":
		if deployment != nil {
			if !deployment.Applied {
				return "未确认写入", false
			}
			if deployment.Verification == "PASSED" {
				return "业务检查通过", false
			}
			return "部署完成", false
		}
		return "构建成功", false
	case failure["type"] == "BUILD" || failure["type"] == "CHECKOUT":
		return "构建失败", true
	case deployment != nil:
		return "部署失败", true
	default:
		return "执行失败", true
	}
}

// Use the actual checkout, including the selected branch of a multi-source
// push. A later commit may fix a failure on the same ref. A different branch
// cannot. For a deployment the write target is authoritative across refs.
func flowIncidentSources(snapshot object) [][2]string {
	if snapshot["deploymentFence"] != nil {
		return nil
	}
	var sources [][2]string
	add := func(src object) {
		repo, ref := field(src, "repositoryId"), field(src, "ref")
		if objectID.MatchString(ref) {
			ref = "" // fixed SHA, not an independently tracked branch
		}
		if repo != "" || ref != "" {
			sources = append(sources, [2]string{repo, ref})
		}
	}
	for _, item := range items(at(snapshot, "simplified", "sources")) {
		add(obj(at(item, "source")))
	}
	if len(sources) == 0 {
		add(obj(snapshot["trigger"]))
	}
	return sources
}

// Recovery is scoped to the recipient, entry, binding, physical target and
// deployment or source identity. A cancellation cannot clear a failure. A failed
// business check requires a subsequent validated write on that same target.
func (q *request) trackFlowIncident(s flowSubscription, run object, failed bool) (bool, error) {
	if run["status"] == "CANCELLED" {
		return false, nil
	}
	id := field(run, "id")
	var raw string
	if err := q.row("select inputs_json from execution_flow_runs where id=?", id).Scan(&raw); err != nil {
		return false, err
	}
	snapshot, err := parseObject(raw)
	if err != nil {
		return false, err
	}
	identity := []any{q.user.ID, s.Since, run["projectId"], run["flowId"], run["serverId"], snapshot["resourceEnvironmentId"], at(snapshot, "deploymentFence", "key")}
	if sources := flowIncidentSources(snapshot); len(sources) > 0 {
		identity = append(identity, sources)
	}
	key := "flow-notice:incident:" + selectionHash(identity)
	var prior flowIncident
	err = q.row("select value_json from system_settings where key=?", key).Scan(&raw)
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &prior); err != nil {
			return false, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	stamp := run["finishedAt"].(int64)
	if stamp < prior.At {
		return false, nil
	}
	d, _ := run["deployment"].(*deploymentResult)
	next := flowIncident{At: stamp}
	if failed {
		next.Failure = id
		next.Verification = prior.Verification || d != nil && d.Verification == "FAILED"
	} else if d != nil && (!d.Applied || prior.Verification && d.Verification != "PASSED") {
		return false, nil
	}
	if _, err = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?) on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at", key, encode(next), stamp); err != nil {
		return false, err
	}
	return !failed && prior.Failure != "", nil
}

func (q *request) deliverFlowResult(s flowSubscription, batch string, ids []string) error {
	a, err := q.teamHistoryAccess()
	if err != nil {
		return err
	}
	runs, _, err := q.teamHistoryRows(a, teamHistoryQuery{project: s.Project, ids: ids, limit: len(ids)})
	if err != nil || len(runs) == 0 {
		return err
	}
	var anchor, firstFailure object
	var stamp int64
	failed, cancelled, recovered := 0, 0, 0
	members := []flowNoticeMember{}
	for _, run := range runs {
		finished, ok := run["finishedAt"].(int64)
		if !ok || !terminalTask(field(run, "status")) {
			return nil
		}
		stamp = max(stamp, finished)
		state, bad := flowResultState(run)
		restored, err := q.trackFlowIncident(s, run, bad)
		if err != nil {
			return err
		}
		if restored {
			recovered++
			state = "已恢复"
		}
		name := field(run, "serverName")
		if name == "" {
			name = "运行 " + field(run, "id")
		}
		members = append(members, flowNoticeMember{field(run, "id"), name, state})
		if bad {
			failed++
			n := obj(run["failure"])
			occurred, _ := n["finishedAt"].(int64)
			previous, _ := firstFailure["finishedAt"].(int64)
			if anchor == nil || n != nil && (firstFailure == nil || occurred > 0 && (previous == 0 || occurred < previous)) {
				anchor, firstFailure = run, n
			}
		} else if run["status"] == "CANCELLED" {
			cancelled++
		}
	}
	if stamp < s.Since || failed == 0 && s.Mode != "ALL" && (s.Mode != "RECOVERY" || recovered == 0) {
		return nil
	}
	if anchor == nil {
		anchor = runs[0]
	}
	title, _ := flowResultState(anchor)
	level := "NORMAL"
	switch {
	case failed > 0:
		level = "FAILURE"
		if failed < len(runs) {
			title = "部分目标失败"
		}
	case cancelled > 0:
		title, level = "已取消", "WARNING"
		if cancelled < len(runs) {
			title = "部分目标取消"
		}
	case recovered > 0:
		title = "已恢复"
	case len(runs) > 1:
		title = "全部目标成功"
	}
	details := []string{fmt.Sprintf("图版本 v%v", anchor["version"])}
	if src := items(anchor["sources"]); len(src) > 0 {
		source := obj(src[0])
		for _, s := range src {
			if at(s, "triggered") == true {
				source = obj(s)
				break
			}
		}
		if ref := field(source, "ref"); ref != "" {
			details = append(details, ref)
		}
		details = append(details, field(source, "commitSha")[:12])
	}
	if delivery := field(anchor, "deliveryId"); delivery != "" {
		details = append(details, "投递 "+delivery)
	}
	if firstFailure != nil {
		details = append(details, field(firstFailure, "name")+" · "+field(firstFailure, "summary"))
	}
	id := uuid.NewString()
	if _, err = q.exec(`insert into operations_notices(id,user_id,event_key,project_id,title,message,href,level,created_at)
		values(?,?,?,?,?,?,?,?,?)`, id, q.user.ID, flowNoticePrefix+batch, s.Project, field(anchor, "flowName")+" · "+title, strings.Join(details, " · "), "#/notifications?run="+field(anchor, "id"), level, stamp); err != nil {
		return err
	}
	_, err = q.exec("insert into system_settings(key,value_json,updated_at) values(?,?,?)", flowNoticeMembers+id, encode(members), stamp)
	return err
}
