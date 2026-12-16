package control

import (
	"encoding/json"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"maps"
	"strings"
)

func canonicalImage(s string) string {
	for _, p := range []string{"index.docker.io/", "registry-1.docker.io/", "docker.io/"} {
		if strings.HasPrefix(s, p) {
			s = strings.TrimPrefix(s, p)
			break
		}
	}
	if strings.HasPrefix(s, "library/") && strings.Count(s, "/") == 1 {
		s = strings.TrimPrefix(s, "library/")
	}
	if !strings.Contains(s, "@") && strings.LastIndex(s, ":") <= strings.LastIndex(s, "/") {
		s += ":latest"
	}
	return s
}
func (q *request) linkImages(server, fingerprint string, images []dockerinventory.Image) error {
	if len(images) == 0 {
		return nil
	}
	ids := make([]string, 0, len(images))
	for _, v := range images {
		ids = append(ids, v.ID)
		for _, ref := range v.Digests {
			_, digest, _ := strings.Cut(ref, "@")
			ids = append(ids, digest)
		}
	}
	rows, e := q.rows(`select a.id,a.logical_artifact_id,a.server_id,a.storage_type,a.storage_key,a.image_digest,a.archive_image_id,a.physical_json,a.artifact_definition_id,a.project_id,p.name as project_name,coalesce(d.name,a.artifact_name,a.image_repository,a.logical_artifact_id,a.id) as name from artifacts a join projects p on p.id=a.project_id left join project_artifact_definitions d on d.id=a.artifact_definition_id where a.artifact_type='DOCKER_IMAGE' and a.storage_type in ('REMOTE_IMAGE','REGISTRY_IMAGE') and a.pruned_at is null and a.lifecycle_state<>'DELETED' and p.deleted_at is null and a.temporary_root_id is null and ((a.server_id=? and a.storage_type='REMOTE_IMAGE') or a.image_digest in (`+q.listParam()+")) order by a.id", server, encode(ids))
	if e != nil {
		return e
	}
	return linkImageRows(server, fingerprint, images, rows)
}

func linkImageRows(server, fingerprint string, images []dockerinventory.Image, rows []object) error {
	type hit struct {
		i   int
		ref string
	}
	refs := map[string][]hit{}
	byID := make(map[string]int, len(images))
	linked := make([]map[string]int, len(images))
	for i, v := range images {
		linked[i] = map[string]int{}
		images[i].Artifacts = []object{}
		byID[v.ID] = i
		for _, ref := range append(append([]string{}, v.Tags...), v.Digests...) {
			k := canonicalImage(ref)
			refs[k] = append(refs[k], hit{i, ref})
		}
	}
	for _, r := range rows {
		origin := canonicalImage(field(r, "storage_key"))
		keys := []string{origin}
		var physical struct {
			Location, ServerID, EngineID, ImageID, HostKeyFingerprint string
			PublishedImage                                            struct{ Reference string }
		}
		if s := field(r, "physical_json"); s != "" {
			if e := json.Unmarshal([]byte(s), &physical); e != nil {
				return e
			}
			if ref := physical.PublishedImage.Reference; ref != "" && canonicalImage(ref) != origin {
				keys = append(keys, canonicalImage(ref))
			}
		}
		id := firstValue(r["logical_artifact_id"], r["id"]).(string)
		type candidate struct {
			hit
			local, identity bool
		}
		isSource := r["server_id"] == server && r["storage_type"] == "REMOTE_IMAGE"
		onRecordedDaemon := func(v *dockerinventory.Image) bool {
			return physical.Location == "DOCKER_ENGINE" && physical.ServerID == server &&
				fingerprint != "" && physical.HostKeyFingerprint == fingerprint &&
				physical.EngineID != "" && physical.EngineID == v.EngineID
		}
		var candidates []candidate
		for _, key := range keys {
			for _, h := range refs[key] {
				v := &images[h.i]
				local := isSource && key == origin && (fingerprint == "" || physical.Location != "DOCKER_ENGINE" || onRecordedDaemon(v))
				identity := firstValue(r["image_digest"], r["archive_image_id"]) == v.ID
				if isSource && physical.Location == "DOCKER_ENGINE" && physical.ImageID != "" {
					identity = physical.ImageID == v.ID
				}
				if r["storage_type"] == "REGISTRY_IMAGE" {
					identity = field(r, "image_digest") != "" && strings.HasSuffix(h.ref, "@"+field(r, "image_digest"))
				}
				if local || identity {
					candidates = append(candidates, candidate{h, local, identity})
				}
			}
		}
		// A historical tag can move or disappear while its original image still exists.
		// Only the registered host and daemon can establish that it is the local instance.
		if i, ok := byID[physical.ImageID]; ok && isSource && onRecordedDaemon(&images[i]) {
			candidates = append(candidates, candidate{hit{i, physical.ImageID}, true, true})
		}
		for _, h := range candidates {
			v := &images[h.i]
			local, identity := h.local, h.identity
			relation, match := "MATCHING_REFERENCE", "TAG_CHANGED"
			if local {
				relation = "REGISTERED"
			}
			if identity {
				match = "IDENTITY"
			}
			link := object{"artifactId": id, "definitionId": r["artifact_definition_id"], "projectId": r["project_id"], "projectName": r["project_name"], "name": r["name"], "reference": h.ref, "match": match, "relation": relation}
			if n, ok := linked[h.i][id]; ok {
				old := v.Artifacts[n]
				if old["match"] == "IDENTITY" && (!local || !identity || old["relation"] == "REGISTERED") {
					continue
				}
				v.Artifacts[n] = link
			} else {
				linked[h.i][id] = len(v.Artifacts)
				v.Artifacts = append(v.Artifacts, link)
			}
		}
	}
	return nil
}
func (q *request) linkRuntimeInstances(server string, kind string, instances []dockerinventory.Instance) error {
	if len(instances) == 0 {
		return nil
	}
	locations, e := q.rows(`select l.id as "locationId",m.revision as "monitorRevision",l.monitor_enabled,l.selector_json,m.runtime_name,m.id as "monitorId",m.name as "monitorName",s.id as "serviceId",s.name as "serviceName",p.id as "projectId",p.name as "projectName" from service_log_sources l join service_monitors m on m.id=l.monitor_id left join services s on s.id=m.service_id left join projects p on p.id=m.project_id where l.server_id=? and l.removed_at is null and l.type=? and s.archived_at is null and p.deleted_at is null order by m.name,l.id`, server, kind)
	if e != nil {
		return e
	}
	type match struct {
		sel     selector
		runtime string
		data    object
	}
	filters := []match{}
	for _, r := range locations {
		var s selector
		if e = json.Unmarshal([]byte(field(r, "selector_json")), &s); e != nil {
			return e
		}
		runtime := field(r, "runtime_name")
		if !s.valid(kind, runtime) {
			return reject(400, "请核对服务日志位置和匹配条件")
		}
		r["monitorEnabled"] = r["monitor_enabled"] == int64(1)
		delete(r, "monitor_enabled")
		delete(r, "runtime_name")
		delete(r, "selector_json")
		filters = append(filters, match{s, runtime, r})
	}
	// Explicit locations take precedence. A log tail usually needs at most
	// one fallback definition, regardless of the number of hosted projects.
	missing := map[string][]int{}
	for i := range instances {
		v := &instances[i]
		for _, f := range filters {
			if runtimeMatch(*v, f.sel, f.runtime) {
				v.Associations = append(v.Associations, f.data)
			}
		}
		if len(v.Associations) != 0 {
			continue
		}
		runtime := v.Runtime
		if runtime == "" {
			runtime = v.Name
			if kind == "SYSTEMD" {
				runtime = strings.TrimSuffix(runtime, ".service")
			}
		}
		missing[runtime] = append(missing[runtime], i)
	}
	if len(missing) == 0 {
		return nil
	}
	query := `select s.runtime_name,s.id as "serviceId",s.name as "serviceName",p.id as "projectId",p.name as "projectName",m.id as "monitorId",m.name as "monitorName" from services s join projects p on p.id=s.project_id left join service_monitors m on m.service_id=s.id where p.deleted_at is null and s.archived_at is null`
	var args []any
	if len(missing) == 1 {
		query += " and s.runtime_name=?"
		for name := range missing {
			args = append(args, name)
		}
	}
	defs, e := q.rows(query, args...)
	if e != nil {
		return e
	}
	for _, def := range defs {
		name := field(def, "runtime_name")
		delete(def, "runtime_name")
		for _, i := range missing[name] {
			v := &instances[i]
			r := maps.Clone(def)
			r["locationId"] = nil
			r["monitorEnabled"] = false
			if v.Runtime == "" || (kind == "DOCKER" && recreationCopy(v.Name)) {
				r["candidate"] = true
			}
			v.Associations = append(v.Associations, r)
		}
	}
	return nil
}
