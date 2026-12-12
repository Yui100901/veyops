package control

import (
	"encoding/json"

	"github.com/Yui100901/veyops/internal/catalog"
)

func (q *request) targetDetail(kind, id string) (object, error) {
	var rows []object
	var e error
	ids := []string{id}
	if kind == "SERVER" {
		rows, e = q.filteredServers(id, false)
	} else {
		rows, e = q.rows("select id,name,description from server_groups where id=?", id)
	}
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "资源不存在")
	}
	out := rows[0]
	if kind == "SERVER_GROUP" {
		members, e := q.rows("select m.server_id from server_group_members m join servers s on s.id=m.server_id where m.group_id=? and s.is_active=1 order by m.sort_order,m.created_at,m.server_id", id)
		if e != nil {
			return nil, e
		}
		ids = []string{}
		for _, m := range members {
			ids = append(ids, field(m, "server_id"))
		}
		out["serverIds"] = ids
	} else {
		out["groups"], e = q.rows("select g.id,g.name from server_groups g join server_group_members m on m.group_id=g.id where m.server_id=? order by g.name,g.id", id)
		if e != nil {
			return nil, e
		}
		out["recentCommands"], e = q.rows(`select x.id,t.id as "taskId",t.task_type as "taskType",t.name,x.status,x.exit_code as "exitCode",x.started_at as "startedAt",x.finished_at as "finishedAt" from task_targets x join tasks t on t.id=x.task_id where x.server_id=? and t.task_type in ('COMMAND','OPERATION_PLAN') order by t.created_at desc,t.id limit 20`, id)
		if e != nil {
			return nil, e
		}
		probes, e := q.rows("select id,details_json,created_at from audit_logs where action='server.test' and resource_type='server' and resource_id=? order by created_at desc limit 20", id)
		if e != nil {
			return nil, e
		}
		for i, p := range probes {
			var d object
			if e = json.Unmarshal([]byte(field(p, "details_json")), &d); e != nil {
				return nil, e
			}
			probes[i] = object{"id": p["id"], "status": d["status"], "checkedAt": firstValue(d["checkedAt"], p["created_at"]), "osType": d["osType"]}
			if v, ok := d["metrics"]; ok {
				probes[i]["metrics"] = v
			}
		}
		out["probeHistory"] = probes
	}
	out["projects"], e = q.targetReferences(kind, id, false)
	if e != nil {
		return nil, e
	}
	out["recentDeployments"], e = q.rows(`select d.id,r.task_id as "taskId",r.project_id as "projectId",d.service_id as "serviceId",d.environment_id as "environmentId",d.server_id as "serverId",d.status,d.health_status as "healthStatus",d.release_version as "releaseVersion",d.started_at as "startedAt",d.finished_at as "finishedAt" from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id where d.server_id in(`+q.listParam()+") order by r.created_at desc,d.id limit 20", encode(ids))
	if e != nil {
		return nil, e
	}
	out["deployedServices"], e = (catalog.Reader{Store: q.api.Database}).ServerDeliveries(q.Context(), ids)
	return out, e
}
