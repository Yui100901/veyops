package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Yui100901/veyops/internal/buildreport"
)

type nodeReport struct {
	buildreport.Summary
	Node     string   `json:"nodeId"`
	Target   string   `json:"serverId"`
	Name     string   `json:"serverName"`
	Attempt  int64    `json:"attempt"`
	Previous *float64 `json:"previousPercent,omitempty"`
}

// Select the final attempt before inspecting receipts. An interrupted or
// missing last result can never inherit an earlier attempt's report.
func (q *request) runReports(id string) ([]nodeReport, error) {
	rows, err := q.rows(`with attempts as (
 select n.position,n.node_id,r.execution_server_id,s.name,st.result_json,
 row_number() over(partition by n.id,st.execution_target_key order by st.step_order desc) as latest,
 count(*) over(partition by n.id,st.execution_target_key) as attempt
 from execution_node_runs n join execution_flow_runs r on r.id=n.run_id and r.deleted_at is null
 join task_steps st on st.task_id=n.task_id and st.execution_target_key=r.execution_server_id
 left join servers s on s.id=r.execution_server_id
 where n.run_id=? and n.node_type in ('BUILD','CHECK','SHELL')
 and st.step_key in ('script','script.retry.1','script.retry.2','script.retry.3','build','build.retry.1','build.retry.2','build.retry.3'))
 select node_id,execution_server_id,name,result_json,attempt from attempts where latest=1 and length(result_json)<=8192 order by position,node_id`, id)
	if err != nil {
		return nil, err
	}
	var reports []nodeReport
	for _, row := range rows {
		var result struct{ Reports []buildreport.Summary }
		if json.Unmarshal([]byte(field(row, "result_json")), &result) != nil || len(result.Reports) > 2 {
			continue
		}
		seen := map[string]bool{}
		attempt, _ := row["attempt"].(int64)
		for _, summary := range result.Reports {
			if !summary.Valid() || seen[summary.Format] {
				continue
			}
			seen[summary.Format] = true
			reports = append(reports, nodeReport{Summary: summary, Node: field(row, "node_id"), Target: field(row, "execution_server_id"), Name: teamHistoryLabel(field(row, "name")), Attempt: attempt})
		}
	}
	return reports, nil
}

func (q *request) reportEvidence(out object, id string) error {
	reports, err := q.runReports(id)
	if err != nil || len(reports) == 0 {
		return err
	}
	out["reports"] = reports
	for _, s := range reports {
		if s.Lines > 0 && q.user.ID != "" {
			return q.compareReports(reports, id)
		}
	}
	return nil
}

// Do not reveal coverage or even the existence of a previous run outside
// the caller's current history scope. Compare only the same published node,
// environment and physical target. Never mix unrelated coverage denominators.
func (q *request) compareReports(reports []nodeReport, id string) error {
	a, err := q.teamHistoryAccess()
	if err != nil {
		return err
	}
	where, args := q.teamHistoryFilter(a, "")
	env := "coalesce(" + q.teamHistoryValue("resourceEnvironmentId") + ",'')"
	var previous string
	err = q.row(`select r.id from execution_flow_runs r join execution_flow_runs cur on
 r.project_id=cur.project_id and r.flow_id=cur.flow_id and r.version=cur.version and r.execution_server_id=cur.execution_server_id
 and r.finished_at<=cur.created_at and r.id<>cur.id
 where cur.id=? and r.deleted_at is null and r.status='SUCCESS' and `+env+"="+strings.ReplaceAll(env, "r.inputs_json", "cur.inputs_json")+
		" and "+where+" order by r.finished_at desc,r.id desc limit 1", append([]any{id}, args...)...).Scan(&previous)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	prior, err := q.runReports(previous)
	if err != nil {
		return err
	}
	for _, p := range prior {
		if p.Lines == 0 {
			continue
		}
		for i, s := range reports {
			if s.Node == p.Node && s.Target == p.Target && s.Lines > 0 {
				percent := 100 * float64(p.Covered) / float64(p.Lines)
				reports[i].Previous = &percent
			}
		}
	}
	return nil
}
