package control

import (
	"errors"
	"maps"
	"slices"

	"github.com/google/uuid"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

func (q *request) releaseVersionIndex() (any, error) {
	project, service, err := q.protectionScope(false)
	if err != nil {
		return nil, err
	}
	requested := ""
	for k, vs := range q.URL.Query() {
		if k != "environmentId" || len(vs) != 1 || len(vs[0]) != 36 || uuid.Validate(vs[0]) != nil {
			return nil, reject(400, "环境筛选无效")
		}
		requested = vs[0]
	}
	envs, err := q.rows(`select e.id,e.name,e.default_target_selection_json,c.target_selection_json,c.target_id
		from environments e left join service_environment_configs c on c.environment_id=e.id and c.service_id=?
		where e.project_id=? and e.archived_at is null order by (c.id is not null or exists(select 1 from deployment_records d where d.environment_id=e.id and d.service_id=?)) desc,e.name,e.id`, service, project, service)
	if err != nil {
		return nil, err
	}
	choices := make([]object, 0, len(envs))
	var selected object
	for _, env := range envs {
		choices = append(choices, object{"id": env["id"], "name": env["name"]})
		if env["id"] == requested || requested == "" && selected == nil {
			selected = env
		}
	}
	out := object{"environments": choices, "environmentId": nil, "targets": []object{}, "reports": []object{}, "latest": nil}
	if selected == nil {
		if requested != "" {
			return nil, reject(404, "项目环境不存在或已归档")
		}
		return out, nil
	}
	id := field(selected, "id")
	out["environmentId"] = id
	targets, err := q.versionCheckTargets(project, service, selected)
	if err != nil {
		var p *problem
		if !errors.As(err, &p) || p.status != 400 {
			return nil, err
		}
		out["blockedReason"] = p.message
		targets = []object{}
	}
	out["targets"] = targets
	reports, err := q.rows(`select id,environment_id as "environmentId",created_at as "createdAt",finished_at as "finishedAt",counts_json from service_version_reports where service_id=? and environment_id=? order by created_at desc,id desc limit 20`, service, id)
	if err != nil {
		return nil, err
	}
	for _, r := range reports {
		r["counts"], err = parseObject(r["counts_json"])
		if err != nil {
			return nil, err
		}
		delete(r, "counts_json")
	}
	out["reports"] = reports
	if len(reports) > 0 {
		out["latest"], err = q.readVersionReport(service, field(reports[0], "id"))
	}
	return out, err
}

func (q *request) versionCheckTargets(project, service string, env object) ([]object, error) {
	selection, err := parseObject(env["target_selection_json"])
	if err != nil {
		return nil, err
	}
	legacy := field(env, "target_id")
	if selection == nil && legacy == "" {
		selection, err = parseObject(env["default_target_selection_json"])
		if err != nil {
			return nil, err
		}
	}
	names := map[string]string{}
	var rows []object
	switch {
	case selection != nil:
		for _, v := range items(selection["serverIds"]) {
			if id, ok := v.(string); ok {
				names[id] = id
			}
		}
		if groups := items(selection["groupIds"]); len(groups) > 0 {
			var groupIDs []string
			for _, raw := range groups {
				id, ok := raw.(string)
				if !ok {
					return nil, reject(400, "发布范围包含无效分组")
				}
				groupIDs = append(groupIDs, id)
			}
			ids, e := q.serverGroupIDs(groupIDs, false)
			if e != nil {
				return nil, e
			}
			for _, id := range ids {
				names[id] = id
			}

		}
	case legacy != "":
		rows, err = q.rows("select server_id as id,server_id as name from deployment_target_servers where target_id=?", legacy)
	default:
		rows, err = q.rows(deliveryHeads+" select server_id as id,coalesce(server_name,server_id) as name from ranked where seq=1 order by server_name,scope_key,server_id,kind", env["id"], project, service)
	}
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		names[field(row, "id")] = field(row, "name")
	}
	if len(names) > 0 {
		rows, err = q.rows("select id,name from servers where id in ("+q.listParam()+")", encode(slices.Sorted(maps.Keys(names))))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			names[field(row, "id")] = field(row, "name")
		}
	}
	out := make([]object, 0, len(names))
	for id, name := range names {
		out = append(out, object{"serverId": id, "serverName": name})
	}
	order := collate.New(language.AmericanEnglish)
	slices.SortFunc(out, func(a, b object) int {
		if cmp := order.CompareString(field(a, "serverName"), field(b, "serverName")); cmp != 0 {
			return cmp
		}
		return order.CompareString(field(a, "serverId"), field(b, "serverId"))
	})
	return out, nil
}
