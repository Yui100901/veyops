package control

import (
	"fmt"
	"net/url"
	"strings"
)

func (q *request) resolveGroupRefs(entries resourceEntries, ids []string) error {
	groups, e := q.loadNodeGroups(ids)
	if e != nil {
		return e
	}
	if e = q.evaluateNodeGroups(groups); e != nil {
		return e
	}
	for _, g := range groups {
		item := entries.get("NODE_GROUP", g.ID)
		item.serverCompatible = g.legacy()
		item.fill(g.Name, g.Composition, "#/nodes?groupId="+url.QueryEscape(g.ID), g.Revision)
		for _, m := range g.Members {
			item.relate("NODE", m.ID)
		}
		for _, b := range g.CommonActions {
			item.Capabilities = append(item.Capabilities, object{"key": b.ID, "version": b.Version, "direction": b.Direction, "ready": b.Ready, "canControl": g.CanControl && b.Ready && len(b.Blocked) == 0})
		}
	}
	return nil
}
func (q *request) resolveGatewayRefs(entries resourceEntries, ids []string) error {
	rows, e := q.rows(`select g.id,g.name,g.status,g.revision,d.node_id from node_gateways g
 left join node_gateway_devices d on g.id=d.gateway_id
 where g.id in (`+q.listParam()+`) order by g.id,d.node_id`, encode(ids))
	if e != nil {
		return e
	}
	for _, row := range rows {
		id := field(row, "id")
		item := entries.get("GATEWAY", id)
		item.fill(field(row, "name"), field(row, "status"), "#/nodes?tab=gateways&gatewayId="+url.QueryEscape(id), row["revision"].(int64))
		item.relate("NODE", field(row, "node_id"))
	}
	return nil
}

// A relationship is a fact in a domain table. Removing an association does
// not delete either resource or reassign a reference to a matching name.
func (q *request) resourceHostServices(entries resourceEntries, column string, ids []string) error {
	rows, e := q.rows(`select distinct rel.server_id,rel.service_id from (
 select l.server_id,m.service_id from service_log_sources l join service_monitors m on m.id=l.monitor_id where l.removed_at is null
 union select t.server_id,c.service_id from service_environment_configs c
 join deployment_target_servers t on t.target_id=c.target_id join environments env on env.id=c.environment_id where env.archived_at is null
 ) rel join nodes n on n.server_id=rel.server_id join services s on s.id=rel.service_id join projects p on s.project_id=p.id
 where s.archived_at is null and p.deleted_at is null and p.id<>? and s.slug<>'_veyops_artifacts' and n.state<>'REMOVED'
 and rel.`+column+" in ("+q.listParam()+") order by rel.server_id,rel.service_id", systemProject, encode(ids))
	if e != nil {
		return e
	}
	for _, r := range rows {
		id, service := field(r, "server_id"), field(r, "service_id")
		entries.get("NODE", id).relate("SERVICE", service)
		entries.get("SERVICE", service).relate("NODE", id)
	}
	return nil
}

type deliveryProvider struct {
	table, id, name, revision, active, path, key string
}

var deliveryProviders = map[string]deliveryProvider{
	"SERVICE":             {"services", "r.id", "r.name", "r.revision", "r.archived_at is null", "services", "serviceId"},
	"REPOSITORY":          {"repositories", "r.id", "r.name", "r.updated_at", "r.archived_at is null", "repositories", "repositoryId"},
	"ARTIFACT_DEFINITION": {"project_artifact_definitions", "r.id", "r.name", "r.updated_at", "true", "artifacts", "artifactDefinitionId"},
	"ARTIFACT_VERSION":    {"artifacts", "coalesce(r.logical_artifact_id,r.id)", "coalesce(r.artifact_name,r.artifact_type)", "r.created_at", "r.lifecycle_state='ACTIVE' and r.pruned_at is null", "artifacts", "artifactId"},
}

func (q *request) resolveDeliveryRefs(entries resourceEntries, kind string, ids []string) error {
	d, ok := deliveryProviders[kind]
	if !ok {
		return reject(400, "未知资源类型")
	}
	extra := ""
	if kind == "SERVICE" {
		extra = " and r.slug<>'_veyops_artifacts'"
	}
	if kind == "ARTIFACT_VERSION" {
		extra = " and r.temporary_root_id is null"
	}
	// For a logical artifact with several physical copies prefer a live copy.
	rows, e := q.rows(fmt.Sprintf(`select %s as id,%s as name,r.project_id,%s as revision,case when p.deleted_at is null and %s then 'ACTIVE' else 'ARCHIVED' end as state
 from %s r join projects p on p.id=r.project_id where p.id<>? and %s in (%s) %s order by state,revision desc,r.id`, d.id, d.name, d.revision, d.active, d.table, d.id, q.listParam(), extra), systemProject, encode(ids))
	if e != nil {
		return e
	}
	for _, row := range rows {
		id := field(row, "id")
		item := entries.get(kind, id)
		if item.Status == "AVAILABLE" {
			continue
		}
		href := "#/projects/" + url.PathEscape(field(row, "project_id")) + "/" + d.path + "?" + d.key + "=" + url.QueryEscape(id)
		item.fill(field(row, "name"), field(row, "state"), href, row["revision"].(int64))
	}
	if kind == "SERVICE" {
		return q.resourceHostServices(entries, "service_id", ids)
	}
	return nil
}

// Observed Docker IDs are scoped by registration location so that two
// daemons may return the same ID and a recreated namesake never inherits it.
func (q *request) containerProjection() string {
	expand := "join json_each(o.instances_json) i"
	if q.api.Database.Dialect == "postgres" {
		expand = "cross join lateral jsonb_array_elements(o.instances_json::jsonb) as i(value)"
	}
	return `select l.id || '/' || (i.value->>'id') as id,l.id as location_id,l.monitor_id,l.server_id,
 i.value->>'name' as name,i.value->>'state' as state from service_monitor_observations o
 join service_log_sources l on l.id=o.location_id join service_monitors m on m.id=l.monitor_id
 join nodes n on n.server_id=l.server_id left join projects p on m.project_id=p.id left join services s on s.id=m.service_id ` + expand + `
 where l.type='DOCKER' and l.removed_at is null and n.state<>'REMOVED' and p.deleted_at is null and s.archived_at is null and (i.value->>'id')<>''`
}
func (q *request) resolveContainerRefs(entries resourceEntries, ids []string) error {
	return q.resourceContainers(entries, "id", ids)
}
func (q *request) resourceContainers(entries resourceEntries, column string, ids []string) error {
	var locations []string
	if column == "id" {
		for _, key := range ids {
			loc, _, _ := strings.Cut(key, "/")
			locations = append(locations, loc)
		}
	} else {
		locations = ids
	}
	rows, e := q.rows(q.containerProjection()+" and l."+column+" in ("+q.listParam()+") order by l.id,id", encode(locations))
	if e != nil {
		return e
	}
	for _, row := range rows {
		id, host := field(row, "id"), field(row, "server_id")
		item := entries.get("CONTAINER", id)
		if item != nil {
			item.fill(field(row, "name"), field(row, "state"), "#/service-management/"+url.PathEscape(field(row, "monitor_id"))+"?panel=instances&locationId="+url.QueryEscape(field(row, "location_id")), 0)
			item.relate("NODE", host)
		}
		entries.get("NODE", host).relate("CONTAINER", id)
	}
	return nil
}
