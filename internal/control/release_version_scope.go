package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/Yui100901/veyops/internal/deliveryexec"
)

// Freeze only the active deployment for each scope. A later unsuccessful
// attempt must not replace the expected version. Include empty locations so
// the report can distinguish an unactivated service from an unreadable host.
const versionHeads = deliveryHeads + `,
 selected as (select distinct server_id,scope_key from ranked where seq=1 and server_id in (%s)),
 places as (select distinct d.server_id,d.environment_id,d.release_scope_key from deployment_records d
  join svc on svc.id=d.service_id join selected i on i.server_id=d.server_id
  where d.activated_at is not null or d.status='SUCCESS'),
 locations as (select server_id,count(*) as n from places group by server_id),
 named as (select m.server_id,count(*) as n,max(m.selector_json) as selector from service_log_sources m
  join svc on svc.id=m.service_id and svc.project_id=m.project_id where m.type='DOCKER' and m.removed_at is null group by m.server_id)
 select i.server_id,i.scope_key,h.record_id,h.task_id,d.release_version,d.deploy_path,d.release_snapshot_json,d.compose_release_json,
  case when l.n=1 and m.n=1 and r.artifact_type_snapshot='DOCKER_IMAGE' and a.artifact_type='DOCKER_IMAGE'
    and d.compose_release_json is null then m.selector end selector,
  case when l.n=1 and m.n=1 and r.artifact_type_snapshot='DOCKER_IMAGE' and a.artifact_type='DOCKER_IMAGE'
    and d.compose_release_json is null then a.physical_json end physical
 from selected i left join ranked h on h.server_id=i.server_id and h.scope_key=i.scope_key and h.seq=1 and h.kind='current'
 left join deployment_records d on d.id=h.record_id
 left join pipeline_runs r on r.id=d.pipeline_run_id
 left join artifacts a on a.id=d.artifact_id and a.project_id=r.project_id
 left join named m on m.server_id=i.server_id left join locations l on l.server_id=i.server_id
 order by i.server_id,i.scope_key`

type versionSelection struct {
	project, service, environment string
	servers                       map[string]bool
}
type checkLocation struct {
	proof           deliveryexec.VersionProof
	scope, revision string
	result          object
}
type versionHost struct {
	id, name  string
	identity  sshTarget
	locations []checkLocation
}
type versionScope struct {
	hosts []*versionHost
	limit int
}

func (q *request) versionSelection() (versionSelection, error) {
	var v versionSelection
	var err error
	v.project, v.service, err = q.protectionScope(false)
	if err != nil {
		return v, err
	}
	body, err := q.body("environmentId", "serverIds")
	if err != nil {
		return v, err
	}
	v.environment = field(body, "environmentId")
	if !buildFilterID(v.environment) {
		return v, reject(400, "环境标识无效")
	}
	if raw, provided := body["serverIds"]; provided {
		ids := items(raw)
		if len(ids) < 1 || len(ids) > 100 {
			return v, reject(400, "请选择 1 至 100 台部署目标")
		}
		v.servers = map[string]bool{}
		for _, item := range ids {
			id, _ := item.(string)
			if !buildFilterID(id) || v.servers[id] {
				return v, reject(400, "部署目标无效或重复")
			}
			v.servers[id] = true
		}
	}
	return v, nil
}

func (v versionSelection) read(q *request, lock bool) (versionScope, error) {
	var scope versionScope
	if _, _, err := q.protectionScope(lock); err != nil {
		return scope, err
	}
	rows, err := q.rows(`select e.id,e.default_target_selection_json,c.target_selection_json,c.target_id
  from environments e left join service_environment_configs c on c.environment_id=e.id and c.service_id=?
  where e.project_id=? and e.id=? and e.archived_at is null`, v.service, v.project, v.environment)
	if err != nil {
		return scope, err
	}
	if len(rows) != 1 {
		return scope, reject(404, "项目环境不存在或已归档")
	}
	eligible, err := q.versionCheckTargets(v.project, v.service, rows[0])
	if err != nil {
		return scope, err
	}
	var ids []string
	byHost := map[string]*versionHost{}
	for _, host := range eligible {
		id := field(host, "serverId")
		if v.servers != nil && !v.servers[id] {
			continue
		}
		entry := &versionHost{id: id, name: field(host, "serverName")}
		byHost[id] = entry
		scope.hosts = append(scope.hosts, entry)
		ids = append(ids, id)
	}
	if v.servers != nil && len(ids) != len(v.servers) {
		return scope, reject(400, "所选服务器不属于该服务环境的部署目标")
	}
	if len(ids) == 0 || len(ids) > 100 {
		return scope, reject(400, "请选择 1 至 100 台部署目标")
	}
	settings, _, _, err := q.operationDefaults(selectedHosts{ProjectIDs: []string{v.project}})
	if err != nil {
		return scope, err
	}
	limit, _ := strconv.Atoi(encode(settings["defaultMaxParallelTargets"]))
	scope.limit = min(6, len(ids), max(1, limit))
	targets, err := q.sshTargets(ids)
	if err != nil {
		var p *problem
		if !errors.As(err, &p) || p.status != 400 {
			return scope, err
		}
		for _, id := range ids {
			one, err := q.sshTargets([]string{id})
			if err == nil {
				byHost[id].identity = one[0]
			} else if !errors.As(err, &p) || p.status != 400 {
				return scope, err
			}
		}
	} else {
		for _, t := range targets {
			byHost[t.ID].identity = t
		}
	}
	heads, err := q.rows(fmt.Sprintf(versionHeads, q.listParam()), v.environment, v.project, v.service, encode(ids))
	if err != nil {
		return scope, err
	}
	for _, row := range heads {
		h := byHost[field(row, "server_id")]
		if h == nil {
			return scope, reject(409, "目标范围已变化，请重新核对")
		}
		h.locations = append(h.locations, v.location(row))
	}
	for _, h := range scope.hosts {
		if len(h.locations) == 0 {
			h.locations = append(h.locations, v.location(object{"scope_key": v.environment}))
		}
	}
	return scope, nil
}

func (v versionSelection) location(row object) checkLocation {
	key := field(row, "scope_key")
	location := row["deploy_path"]
	if location == nil {
		var parts []any
		if json.Unmarshal([]byte(key), &parts) == nil && len(parts) > 4 && (parts[3] == "FILE" || parts[3] == "COMPOSE") {
			if s, ok := parts[4].(string); ok {
				location = s
			}
		}
	}
	proof := deliveryexec.RecordedVersion(v.project, v.service, v.environment, field(row, "deploy_path"), field(row, "release_snapshot_json"), field(row, "compose_release_json"))
	if row["selector"] != nil && row["physical"] != nil {
		snapshot, e1 := parseObject(row["release_snapshot_json"])
		selector, e2 := parseObject(row["selector"])
		img, e3 := parseObject(row["physical"])
		if e1 == nil && e2 == nil && e3 == nil && snapshot["graphDeployment"] == nil && selector["kind"] == "CONTAINER_NAME" && img["kind"] == "DOCKER_IMAGE" && img["location"] == "DOCKER_ENGINE" && img["serverId"] == row["server_id"] {
			proof = deliveryexec.NamedContainerProof(field(selector, "name"), field(img, "engineId"), field(img, "hostKeyFingerprint"), field(img, "imageId"), field(img, "platform"))
		}
	}
	var expected any
	if id := proof.Expected(); id != "" {
		expected = id
	}
	return checkLocation{scope: key, proof: proof, revision: selectionHash(row), result: object{
		"scopeKey": key, "location": location, "expectedRecordId": row["record_id"], "releaseTaskId": row["task_id"], "releaseVersion": row["release_version"], "expected": expected, "actual": nil,
	}}
}
