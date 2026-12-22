package control

import (
	"encoding/json"
	"github.com/Yui100901/veyops/internal/catalog"
)

func (q *request) projectView(id string) (object, error) {
	return q.readProject(id, false)
}

func (q *request) readProject(id string, delivery bool) (object, error) {
	return q.projectInfo(id, delivery, false)
}
func (q *request) projectInfo(id string, delivery, brief bool) (object, error) {
	query := `select id,name,slug,description,tags_json,status,created_at as "createdAt",deleted_at,
		(select count(*) from project_environment_sets where project_id=p.id and archived_at is null) as "environmentSetCount"
		from projects p where p.id=?`
	args := []any{id}
	if !delivery {
		query += " and p.id<>? and p.deleted_at is null"
		args = append(args, systemProject)
	}
	rows, e := q.rows(query, args...)
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, reject(404, "项目不存在")
	}
	p := rows[0]
	if delivery {
		p["archived"] = p["deleted_at"] != nil
	}
	delete(p, "deleted_at")
	var tags []string
	if e = json.Unmarshal([]byte(field(p, "tags_json")), &tags); e != nil {
		return nil, e
	}
	p["tags"] = tags
	delete(p, "tags_json")
	ws, e := q.workspaceState(id)
	if e != nil {
		return nil, e
	}
	p["workspace"] = ws
	if brief || !ws.Delivery {
		p["repositories"], p["services"], p["environments"], p["deploymentTargets"], p["recentDeployments"] = []object{}, []object{}, []object{}, []object{}, []object{}
		p["serviceCount"], p["environmentCount"] = 0, 0
		return p, nil
	}
	rows, e = q.rows(`select r.*,s.enabled,s.state,s.cache_nonce,s.credential_id as source_credential,c.nonce,c.status as cred_status,remote.clone_url as remote_url,remote.archived from repositories r left join git_sources s on s.id=r.git_source_id left join credentials c on c.id=s.credential_id left join git_source_repos remote on remote.source_id=s.id and remote.remote_id=r.git_remote_id where r.project_id=? and r.archived_at is null order by r.created_at,r.id`, id)
	if e != nil {
		return nil, e
	}
	repos := []object{}
	for _, r := range rows {
		repo := repoDto(r)
		if r["git_source_id"] != nil {
			switch {
			case r["enabled"] != int64(1):
				repo["sourceNotice"] = "Git 来源已停用，请核对仓库"
			case r["state"] != "READY" || r["source_credential"] != nil && (r["cred_status"] != "ACTIVE" || r["cache_nonce"] != r["nonce"]):
				repo["sourceNotice"] = "来源摘要待核对"
			case r["remote_url"] == nil:
				repo["sourceNotice"] = "远端仓库已移除或授权已收回，请核对"
			case cloneKey(field(r, "clone_url")) != cloneKey(field(r, "remote_url")):
				repo["sourceNotice"] = "远端克隆地址已变化，请核对项目配置"
			case r["archived"] == int64(1):
				repo["sourceNotice"] = "远端仓库已归档"
			}
		}
		repos = append(repos, repo)
	}
	p["repositories"] = repos
	rows, e = q.rows(`select id,name,slug,environment_type as "environmentType",repository_env_file as "repositoryEnvFile",description,default_target_selection_json from environments where project_id=? and archived_at is null and slug<>'_veyops_graph' order by created_at,id`, id)
	if e != nil {
		return nil, e
	}
	for _, row := range rows {
		var selection any
		if raw := field(row, "default_target_selection_json"); raw != "" {
			if e = json.Unmarshal([]byte(raw), &selection); e != nil {
				return nil, e
			}
		}
		delete(row, "default_target_selection_json")
		row["defaultTargetSelection"] = selection
	}
	p["environments"] = rows
	p["environmentCount"] = len(rows)
	services, e := q.projectServices(id, "")
	if e != nil {
		return nil, e
	}
	p["services"] = services
	p["serviceCount"] = len(services)
	return p, nil
}
func (q *request) projectServices(project, id string) ([]object, error) {
	filter := ""
	args := []any{project}
	if id != "" {
		filter = " and s.id=?"
		args = append(args, id)
	}
	services, e := q.rows(`select id,name,slug,description,service_type as "serviceType",runtime_name as "runtimeName",project_id as "projectId",revision,log_settings_json from services s where project_id=? and archived_at is null`+filter+" order by created_at,id", args...)
	if e != nil {
		return nil, e
	}
	by := map[string]object{}
	for _, s := range services {
		var c collection
		if e = json.Unmarshal([]byte(field(s, "log_settings_json")), &c); e != nil {
			return nil, e
		}
		c.expand()
		s["logCollection"] = c
		delete(s, "log_settings_json")
		s["addresses"] = []object{}
		by[field(s, "id")] = s
	}
	links, e := q.rows(`select a.*,h.host,p.enabled,p.revision,p.server_id as "serverId",p.current_json as observation,p.certificate_days as days,l.name as location from service_addresses a join services s on s.id=a.service_id left join servers h on h.id=a.binding_server_id left join address_probes p on p.address_id=a.id left join servers l on l.id=p.server_id where s.project_id=? and s.archived_at is null`+filter+" order by a.service_id,a.position,a.id", args...)
	if e != nil {
		return nil, e
	}
	for _, r := range links {
		href := catalog.ResolveServiceAddress(field(r, "url"), field(r, "binding_server_id"), field(r, "binding_json"), field(r, "host"))
		link := object{"id": r["id"], "name": r["name"], "url": href}
		if r["binding_json"] != nil && r["binding_server_id"] != nil {
			var b object
			if e = json.Unmarshal([]byte(field(r, "binding_json")), &b); e != nil {
				return nil, e
			}
			if b != nil {
				b["serverId"] = r["binding_server_id"]
				link["binding"] = b
			}
		}
		if p := catalog.AddressProbe(r, href); p != nil {
			link["probe"] = p
		}
		s := by[field(r, "service_id")]
		if s != nil {
			s["addresses"] = append(s["addresses"].([]object), link)
		}
	}
	return services, nil
}
