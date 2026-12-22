package control

import (
	"encoding/json"

	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/go-chi/chi/v5"
)

func (a *API) projectReads(r chi.Router) {
	a.route(r, "GET", "projects", 200, signed, (*request).listProjects)
	a.route(r, "GET", "projects/{project}", 200, signed, (*request).projectDetail)
	a.route(r, "GET", "projects/{project}/delivery-context", 200, signed, (*request).deliveryContext)
	a.route(r, "GET", "projects/{project}/resource-references", 200, signed, (*request).projectInventory)
	a.route(r, "GET", "projects/{project}/recent-service-graph-runs", 200, signed, (*request).recentProjectRuns)
	a.route(r, "GET", "projects/{project}/services/{service}/recent-graph-runs", 200, signed, (*request).recentServiceRuns)
	a.route(r, "GET", "projects/{project}/services/{service}/recent-deployments", 200, signed, (*request).recentServiceDeployments)
}

func (q *request) listProjects() (any, error) {
	rows, err := q.rows(`select p.id,p.slug,p.name,p.description,p.status,p.tags_json,p.created_at as "createdAt",
		(select count(*) from services where project_id=p.id and archived_at is null and slug<>'_veyops_artifacts') as "serviceCount",
		(select count(*) from environments where project_id=p.id and archived_at is null and slug<>'_veyops_graph') as "environmentCount",
		(select count(*) from project_environment_sets where project_id=p.id and archived_at is null) as "environmentSetCount"
		from projects p where p.deleted_at is null and p.id<>? order by p.created_at desc,p.id`, systemProject)
	if err != nil {
		return nil, err
	}
	byID := map[string]object{}
	include := q.URL.Query().Get("include") == "addresses"
	for _, row := range rows {
		var tags []string
		if err := json.Unmarshal([]byte(field(row, "tags_json")), &tags); err != nil {
			return nil, err
		}
		row["tags"] = tags
		delete(row, "tags_json")
		if include {
			row["services"], row["addresses"] = []object{}, []object{}
			byID[field(row, "id")] = row
		}
	}
	if !include || len(rows) == 0 {
		return rows, nil
	}
	services, err := q.rows(`select s.id,s.name,s.project_id from services s join projects p on p.id=s.project_id
		where s.archived_at is null and s.slug<>'_veyops_artifacts' and p.deleted_at is null and p.id<>? order by s.name,s.id`, systemProject)
	if err != nil {
		return nil, err
	}
	for _, svc := range services {
		if row := byID[field(svc, "project_id")]; row != nil {
			delete(svc, "project_id")
			row["services"] = append(row["services"].([]object), svc)
		}
	}
	links, err := q.rows(`select s.project_id,s.name as "serviceName",a.service_id as "serviceId",a.id,a.name,a.url,
		a.binding_server_id,a.binding_json,h.host,b.enabled,b.revision,b.server_id as "serverId",b.current_json as observation,
		b.certificate_days as days,l.name as location from service_addresses a join services s on s.id=a.service_id
		join projects p on p.id=s.project_id left join servers h on h.id=a.binding_server_id
		left join address_probes b on b.address_id=a.id left join servers l on l.id=b.server_id
		where p.deleted_at is null and p.id<>? and s.archived_at is null order by s.name,s.id,a.position,a.id`, systemProject)
	if err != nil {
		return nil, err
	}
	for _, r := range links {
		p := byID[field(r, "project_id")]
		if p == nil {
			continue
		}
		url := catalog.ResolveServiceAddress(field(r, "url"), field(r, "binding_server_id"), field(r, "binding_json"), field(r, "host"))
		link := object{"id": r["id"], "name": r["name"], "serviceId": r["serviceId"], "serviceName": r["serviceName"], "environmentName": nil, "url": url}
		if v := catalog.AddressProbe(r, url); v != nil {
			link["probe"] = v
		}
		p["addresses"] = append(p["addresses"].([]object), link)
	}
	return rows, nil
}

func (q *request) projectDetail() (any, error) {
	id := q.graphProject()
	p, err := q.projectView(id)
	if err != nil {
		return nil, err
	}
	if ws, _ := p["workspace"].(workspaceState); !ws.Delivery {
		return p, nil
	}
	rows, err := q.rows(`select t.id,t.name,t.description,m.server_id from deployment_targets t left join deployment_target_servers m on m.target_id=t.id
		where t.id in (select c.target_id from service_environment_configs c join services s on s.id=c.service_id
		join environments e on e.id=c.environment_id where s.project_id=? and e.project_id=s.project_id and s.archived_at is null and e.archived_at is null)
		order by t.name,t.id,m.sort_order,m.server_id`, id)
	if err != nil {
		return nil, err
	}
	targets := []object{}
	byID := map[string]object{}
	for _, row := range rows {
		key := field(row, "id")
		target := byID[key]
		if target == nil {
			target = object{"id": key, "name": row["name"], "description": row["description"], "serverIds": []string{}}
			targets = append(targets, target)
			byID[key] = target
		}
		if host := field(row, "server_id"); host != "" {
			target["serverIds"] = append(target["serverIds"].([]string), host)
		}
	}
	p["deploymentTargets"] = targets
	p["recentDeployments"], err = q.projectDeployments(id, "", "", 20)
	return p, err
}

func (q *request) deliveryContext() (any, error) {
	id := q.graphProject()
	p, err := q.readProject(id, true)
	if err != nil {
		return nil, err
	}
	p["archivedServices"], err = q.rows("select id,name from services where project_id=? and archived_at is not null and slug<>'_veyops_artifacts' order by name,id", id)
	if err != nil {
		return nil, err
	}
	p["archivedEnvironments"], err = q.rows("select id,name from environments where project_id=? and archived_at is not null and slug<>'_veyops_graph' order by name,id", id)
	if err != nil {
		return nil, err
	}
	repos, err := q.rows("select id from repositories where project_id=? and archived_at is not null order by id", id)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(repos))
	for _, r := range repos {
		ids = append(ids, field(r, "id"))
	}
	p["archivedRepositories"] = ids
	return p, nil
}

func (q *request) projectInventory() (any, error) {
	id := q.graphProject()
	if err := q.project(id); err != nil {
		return nil, err
	}
	refs, err := q.projectRefs(referenceScope{project: id, mode: "all", historyLimit: 100})
	if err != nil {
		return nil, err
	}
	byHost := map[string][]object{}
	selected := map[string]bool{}
	ids := []string{}
	for _, r := range refs {
		if r["resourceType"] != "SERVER" {
			continue
		}
		host := field(r, "resourceId")
		byHost[host] = append(byHost[host], r)
		switch r["state"] {
		case "CONFIGURED", "DRAFT", "RUNNABLE":
			if !selected[host] {
				selected[host] = true
				ids = append(ids, host)
			}
		}
	}
	hosts, err := q.rows("select id,name,host,port,status,is_active from servers where id in("+q.listParam()+") order by name,id", encode(ids))
	if err != nil {
		return nil, err
	}
	for _, h := range hosts {
		h["active"] = h["is_active"] == int64(1)
		delete(h, "is_active")
		h["references"] = byHost[field(h, "id")]
	}
	return object{"servers": hosts, "references": refs}, nil
}
