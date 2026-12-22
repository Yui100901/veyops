package control

import (
	"database/sql"
	"errors"
)

// Both detail endpoints have already checked access to the run. Project only
// the finite step protocol, never task payloads, scripts or arbitrary stderr.
func (q *request) entryEvidence(result object, id string, input object, start any) error {
	if limit, ok := at(input, "simplified", "scheduling", "timeoutSeconds").(float64); ok && limit > 0 {
		clock := object{"timeoutSeconds": limit}
		if admitted, ok := start.(int64); ok {
			clock["expiresAt"] = admitted + int64(limit)*1000
			var details string
			err := q.row("select details_json from audit_logs where resource_type='flow-run' and resource_id=? and action='execution-flow.timeout' limit 1", id).Scan(&details)
			if err == nil {
				info, err := parseObject(details)
				if err != nil {
					return err
				}
				clock["timedOut"] = true
				for _, key := range items(info["nodeIds"]) {
					if name, ok := key.(string); ok && flowPath.MatchString(name) {
						clock["nodeIds"] = append(items(clock["nodeIds"]), name)
					}
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		result["executionLimit"] = clock
	}
	retries, err := q.rows(`select n.node_id as "nodeId",s.status,s.exit_code as "exitCode",s.started_at as "startedAt",s.finished_at as "finishedAt"
 from execution_node_runs n join task_steps s on s.task_id=n.task_id
 where n.run_id=? and n.node_type in ('BUILD','CHECK')
 and s.step_key in ('script','script.retry.1','script.retry.2','script.retry.3','build','build.retry.1','build.retry.2','build.retry.3')
 and exists(select 1 from task_steps x where x.task_id=s.task_id and x.step_key in ('script.retry.1','build.retry.1'))
 order by n.position,s.step_order`, id)
	if err != nil {
		return err
	}
	if len(retries) > 0 {
		counts := map[string]int{}
		for _, step := range retries {
			node := field(step, "nodeId")
			counts[node]++
			step["attempt"] = counts[node]
		}
		result["stepAttempts"] = retries
	}
	if err := q.cacheEvidence(result, id); err != nil {
		return err
	}
	return q.reportEvidence(result, id)
}
