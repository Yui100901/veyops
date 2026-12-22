package control

import (
	"encoding/json"

	"github.com/Yui100901/veyops/internal/depcache"
)

// Both detail endpoints already checked the run and target. Never project
// a raw cache manifest or another project's repository paths.
func (q *request) cacheEvidence(out object, id string) error {
	rows, err := q.rows(`select n.node_id,st.result_json,st.started_at,st.finished_at
 from execution_node_runs n join execution_flow_runs r on r.id=n.run_id and r.deleted_at is null
 join task_steps st on st.task_id=n.task_id and st.execution_target_key=r.execution_server_id
 where n.run_id=? and n.node_type='BUILD' and st.step_key='install' and length(st.result_json)<=8192 order by n.position`, id)
	if err != nil {
		return err
	}
	var results []object
	for _, row := range rows {
		var receipt struct{ DependencyCache *depcache.Receipt }
		if json.Unmarshal([]byte(field(row, "result_json")), &receipt) != nil || receipt.DependencyCache == nil || !receipt.DependencyCache.Valid() {
			continue
		}
		start, _ := row["started_at"].(int64)
		end, _ := row["finished_at"].(int64)
		results = append(results, object{"nodeId": row["node_id"], "cache": receipt.DependencyCache, "durationMs": max(int64(0), end-start)})
	}
	if len(results) > 0 {
		out["dependencyCaches"] = results
	}
	return nil
}
