package control

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/tasklog"
)

// Retire a whole submission together. Descendants, initial batch targets and
// later single-host attempts share a rank within their project and entry.
type historyRetentionGroup struct {
	Key, Project, Lane       string
	Finished                 int64
	Runs, Tasks              []string
	Logs                     []retentionLog
	Active, Failed           bool
	Protected, HistoryReason string
}
type retentionLog struct {
	ID, Key       string
	Created, Size int64
}
type retentionPlan struct {
	Hash                  string
	History, Logs, Groups int
	Bytes                 int64
	Skipped               map[string]int
	Candidates            []historyRetentionGroup
}

func (p *retentionPlan) preview() object {
	return object{"previewHash": p.Hash, "history": p.History, "groups": p.Groups, "logs": p.Logs, "estimatedBytes": p.Bytes, "skipped": p.Skipped, "batchSize": retentionBatch}
}

func (g *historyRetentionGroup) observe(status string, finish int64) {
	if !terminalTask(status) && status != "SKIPPED" || finish <= 0 {
		g.Active = true
	}
	g.Finished = max(g.Finished, finish)
	if status == "NEEDS_ATTENTION" {
		g.Protected = "远端结果待核查"
	}
	if status != "SUCCESS" && status != "SKIPPED" {
		g.Failed = true
	}
}

func (q *request) historyRetentionGroups(stamp int64) (map[string]*historyRetentionGroup, error) {
	groups := map[string]*historyRetentionGroup{}
	byRun := map[string]*historyRetentionGroup{}
	byTask := map[string]*historyRetentionGroup{}
	associate := func(id string, g *historyRetentionGroup) {
		if id == "" {
			return
		}
		if other := byTask[id]; other != nil {
			if other != g {
				other.Protected = "共享任务"
				g.Protected = "共享任务"
			}
			return
		}
		byTask[id] = g
		g.Tasks = append(g.Tasks, id)
	}
	windows, err := q.flowSubscriptionWindows()
	if err != nil {
		return nil, err
	}
	rows, err := q.rows(`with recursive tree(id,root) as (
 select id,id from execution_flow_runs where parent_run_id is null
 union all select r.id,t.root from execution_flow_runs r join tree t on r.parent_run_id=t.id)
 select r.id,r.project_id,r.task_id,r.status,r.finished_at,r.deleted_at,r.workspace_path,r.workspace_cleaned_at,
 root.flow_id,coalesce(m.batch_id,l.event_id,root.id) as batch,root.project_id as project,
 root.finished_at as result_at,d.key as processed,
 case when p.deleted_at is null and p.id is not null then 1 else 0 end as live
 from tree join execution_flow_runs r on tree.id=r.id join execution_flow_runs root on root.id=tree.root
 left join projects p on p.id=root.project_id
 left join release_batch_members m on m.run_id=root.id
 left join execution_graph_trigger_event_runs l on l.run_id=root.id
 left join system_settings d on d.key=?||coalesce(case when m.attempt=1 then m.batch_id end,l.event_id,root.id)
 order by r.id`, flowNoticeDone)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		key := "run/" + field(row, "batch")
		g := groups[key]
		if g == nil {
			g = &historyRetentionGroup{Key: key, Project: field(row, "project"), Lane: "flow/" + field(row, "flow_id")}
			groups[key] = g
		}
		if g.Project != row["project_id"] || g.Lane != "flow/"+field(row, "flow_id") || row["live"] != int64(1) || g.Project == systemProject {
			g.Protected = "项目或批次已变化"
		}
		id := field(row, "id")
		byRun[id] = g
		if row["deleted_at"] == nil {
			g.Runs = append(g.Runs, id)
		}
		finished, _ := row["finished_at"].(int64)
		g.observe(field(row, "status"), finished)
		associate(field(row, "task_id"), g)
		if first, ok := windows.first(g.Project, field(row, "flow_id")); ok && row["processed"] == nil {
			if resultAt, _ := row["result_at"].(int64); resultAt >= first {
				g.HistoryReason = "站内通知待汇总"
			}
		}
		if row["workspace_path"] != nil && row["workspace_cleaned_at"] == nil {
			g.HistoryReason = "工作区仍保留"
		}
	}
	nodes, err := q.rows("select run_id,task_id,status,evidence_json from execution_node_runs where task_id is not null or evidence_json is not null or status not in (" + archiveTerminal + ",'SKIPPED') order by id")
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		g := byRun[field(n, "run_id")]
		if g == nil {
			return nil, reject(409, "执行记录来源不完整，已停止清理")
		}
		if !terminalTask(field(n, "status")) && n["status"] != "SKIPPED" {
			g.Active = true
		}
		associate(field(n, "task_id"), g)
		if n["evidence_json"] != nil {
			var evidence struct {
				SnapshotTaskID string `json:"snapshotTaskId"`
			}
			if json.Unmarshal([]byte(field(n, "evidence_json")), &evidence) != nil {
				return nil, reject(409, "任务快照无效，已停止清理")
			}
			associate(evidence.SnapshotTaskID, g)
		}
	}
	if err = q.retentionReferences(byRun, stamp); err != nil {
		return nil, err
	}
	tasks, err := q.rows(`select t.id,t.project_id,t.task_type,t.status,t.lease_owner,t.created_at,t.finished_at,t.log_file_key,t.log_size_bytes,
 s.key as cleaned,case when t.idempotency_key like 'execution-flow:%' then 1 else 0 end as linked,
 case when exists(select 1 from task_targets x where x.task_id=t.id and x.status not in (`+archiveTerminal+`,'SKIPPED'))
 or exists(select 1 from task_steps x where x.task_id=t.id and x.status not in (`+archiveTerminal+`,'SKIPPED')) then 1 else 0 end as busy
 from tasks t left join system_settings s on s.key=?||t.id order by t.id`, prunedTaskLog)
	if err != nil {
		return nil, err
	}
	owners := map[string]*historyRetentionGroup{}
	for _, task := range tasks {
		id, project := field(task, "id"), field(task, "project_id")
		g := byTask[id]
		if g == nil {
			key := "task/" + id
			g = &historyRetentionGroup{Key: key, Project: project, Lane: "task/" + field(task, "task_type")}
			if task["linked"] == int64(1) || task["task_type"] == "GRAPH_MODULE" {
				g.Protected = "执行链关联待核查"
			}
			groups[key] = g
		} else if project != "" && project != g.Project {
			g.Protected = "跨项目任务"
		}
		finished, _ := task["finished_at"].(int64)
		g.observe(field(task, "status"), finished)
		if task["lease_owner"] != nil || task["busy"] == int64(1) {
			g.Active = true
		}
		key := field(task, "log_file_key")
		if key == "" {
			continue
		}
		if previous := owners[key]; previous != nil {
			previous.Protected = "共享日志"
			g.Protected = "共享日志"
		}
		owners[key] = g
		if task["cleaned"] != nil {
			continue
		}
		created, _ := task["created_at"].(int64)
		size, _ := task["log_size_bytes"].(int64)
		if !tasklog.OwnedKey(id, key, created) {
			g.Protected = "日志归属不明"
		}
		g.Logs = append(g.Logs, retentionLog{id, key, created, max(0, size)})
	}
	return groups, nil
}

func (q *request) retentionPlan(config retentionSettings, at int64) (retentionPlan, error) {
	p := retentionPlan{Skipped: map[string]int{}}
	groupMap, err := q.historyRetentionGroups(at)
	if err != nil {
		return p, err
	}
	groups := make([]*historyRetentionGroup, 0, len(groupMap))
	for _, g := range groupMap {
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b *historyRetentionGroup) int {
		if n := cmp.Compare(b.Finished, a.Finished); n != 0 {
			return n
		}
		return cmp.Compare(a.Key, b.Key)
	})
	ranks := map[[2]string]int{}
	for _, g := range groups {
		rules := config.effective(g.Project)
		if rules.History.Mode == "DISABLED" && rules.Logs.Mode == "DISABLED" {
			continue
		}
		if g.Active {
			p.Skipped["仍在执行或缺少结束时间"]++
			continue
		}
		lane := [2]string{g.Project, g.Lane}
		ranks[lane]++
		dueHistory := len(g.Runs) > 0 && rules.History.due(g.Finished, at, ranks[lane], g.Failed)
		dueLogs := len(g.Logs) > 0 && rules.Logs.due(g.Finished, at, ranks[lane], g.Failed)
		if !dueHistory && !dueLogs {
			if g.Failed && (len(g.Runs) > 0 || len(g.Logs) > 0) {
				p.Skipped["失败或取消记录保留中"]++
			}
			continue
		}
		if g.Protected != "" {
			p.Skipped[g.Protected]++
			continue
		}
		if dueHistory && g.HistoryReason != "" {
			p.Skipped[g.HistoryReason]++
			dueHistory = false
		}
		if !dueHistory && !dueLogs {
			continue
		}
		if dueHistory {
			p.History += len(g.Runs)
			p.Groups++
		} else {
			g.Runs = nil
			g.Tasks = nil
		}
		if !dueLogs {
			g.Logs = nil
		}
		p.Logs += len(g.Logs)
		for _, l := range g.Logs {
			p.Bytes += l.Size
		}
		slices.Sort(g.Tasks)
		p.Candidates = append(p.Candidates, *g)
	}
	slices.SortFunc(p.Candidates, func(a, b historyRetentionGroup) int { return strings.Compare(a.Key, b.Key) })
	p.Hash = selectionHash([]any{config, p.Candidates})
	return p, nil
}
