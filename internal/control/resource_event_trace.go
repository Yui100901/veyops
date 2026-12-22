package control

import "encoding/json"

// Only local task/run relationships can extend a trace. Neither a posted
// trace ID nor a property value may select an ancestor.
func (q *request) inheritEventTrace(v *resourceEvent) error {
	var run string
	switch v.Origin {
	case "FLOW", "DELIVERY":
		run = field(v.Data, "runId")
	case "PROPERTY":
		op := field(v.Evidence, "operationId")
		if op == "" || v.Source.Kind != "NODE" {
			return nil
		}
		rows, e := q.rows(`select n.run_id from node_action_targets a join execution_node_runs n on n.task_id=a.task_id
   join tasks t on t.id=a.task_id and t.origin='FLOW'
   where a.operation_id=? and a.node_id=? and a.sent_at is not null and n.node_type='RESOURCE_ACTION'`, op, v.Source.ID)
		if e != nil || len(rows) != 1 {
			return e
		}
		run = field(rows[0], "run_id")
	default:
		return nil
	}
	for hops := 0; run != ""; hops++ {
		if hops >= flowEventDepth {
			v.Depth = flowEventDepth
			return nil
		}
		rows, e := q.rows(`select s.event_id,s.trace_id,s.depth,r.parent_run_id,r.trigger_type,
   case when r.trigger_type='UPSTREAM' then r.inputs_json else '' end as link
   from execution_flow_runs r left join flow_event_starts s on s.run_id=r.id where r.id=?`, run)
		if e != nil || len(rows) == 0 {
			return e
		}
		r := rows[0]
		if id := field(r, "trace_id"); id != "" {
			v.Trace, v.Cause, v.Depth = id, field(r, "event_id"), int(r["depth"].(int64))+hops+1
			return nil
		}
		if r["trigger_type"] == flowEventKind {
			v.Depth = flowEventDepth
			return nil
		}
		run = field(r, "parent_run_id")
		if run == "" && r["trigger_type"] == "UPSTREAM" {
			var in object
			if e = json.Unmarshal([]byte(field(r, "link")), &in); e != nil {
				return e
			}
			run = field(obj(in["trigger"]), "upstreamRunId")
		}
	}
	return nil
}
