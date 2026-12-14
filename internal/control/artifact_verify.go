package control

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/google/uuid"
)

type artifactCheck struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

var (
	artifactAvailable = artifactCheck{Status: "AVAILABLE"}
	artifactMissing   = artifactCheck{"MISSING", "已确认产物实物不存在"}
	artifactChanged   = artifactCheck{"CHANGED", "产物类型、身份、摘要或实际位置已变化"}
	artifactUnknown   = artifactCheck{"UNVERIFIABLE", "无法核对产物，请检查执行端连通性、凭据和权限"}
)

type artifactEvidence struct {
	Row, Physical, Registry object
	Host                    sshTarget
}
type artifactSelection struct {
	Checks         []artifactEvidence
	Destinations   []sshTarget
	InvalidTargets bool
	Logical        string
}

// The online check is deliberately outside the DB transaction. We re-resolve
// everything it observed atomically before writing a result or allowing use.
func (q *request) checkArtifactSelection() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	b, err := q.body("projectId", "serverIds")
	if err != nil {
		return nil, err
	}
	project, err := uuid.Parse(field(b, "projectId"))
	if err != nil || len(field(b, "projectId")) != 36 {
		return nil, reject(400, "请指定有效的项目")
	}
	ids, err := fileIDs(b["serverIds"], true)
	if err != nil {
		return nil, err
	}
	return q.probeArtifacts(id, project.String(), nil, ids)
}

func (q *request) verifyArtifacts() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	b, err := q.body("instanceIds")
	if err != nil {
		return nil, err
	}
	var ids []string
	if b["instanceIds"] != nil {
		ids, err = fileIDs(b["instanceIds"], true)
		if err != nil {
			return nil, reject(400, "请提供不重复的产物实例，最多 100 项")
		}
	}
	return q.probeArtifacts(id, "", ids, nil)
}

func (q *request) probeArtifacts(id, project string, instances, dest []string) (any, error) {
	selection := project != ""
	snapshot := func(r *request) (any, error) { return r.artifactSelection(id, project, instances, dest) }
	raw, err := readSnapshot(operator, snapshot)(q)
	if err != nil {
		return nil, err
	}
	before := raw.(artifactSelection)
	if selection && len(before.Checks) == 0 {
		return artifactCheck{"MISSING", "该版本已清理或已移除"}, nil
	}
	if before.InvalidTargets {
		return artifactCheck{"UNVERIFIABLE", "部分执行目标不可用，请核对服务器、凭据和主机指纹"}, nil
	}
	checks, err := q.checkArtifactEvidence(before, selection)
	if err != nil {
		return nil, err
	}
	finish := func(r *request) (any, error) {
		if !selection {
			if err := r.graphLock(); err != nil {
				return nil, err
			}
			for _, ev := range before.Checks {
				if _, err := r.exec("update artifacts set id=id where id=?", ev.Row["id"]); err != nil {
					return nil, err
				}
			}
		}
		current, err := snapshot(r)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(before, current) {
			return nil, reject(409, "产物、凭据或关联目标在校验期间发生变化，请重新验证")
		}
		if selection {
			return checks[0], nil
		}
		for i, ev := range before.Checks {
			check := checks[i]
			instance := field(ev.Row, "id")
			verified, _ := ev.Row["verified_at"].(int64)
			_, err := r.exec("update artifacts set verification_status=?,verification_reason=?,verified_at=?,verified_by=? where id=? and lifecycle_state='ACTIVE'", check.Status, nullText(check.Reason), max(now(), verified+1), r.user.ID, instance)
			if err != nil {
				return nil, err
			}
			if err = r.audit("artifact.verify", "artifact", instance, object{"artifactId": before.Logical, "status": check.Status}); err != nil {
				return nil, err
			}
		}
		return r.artifactDetail()
	}
	if selection {
		return readSnapshot(operator, finish)(q)
	}
	return q.write(operator, false, finish)
}

func (q *request) checkArtifactEvidence(s artifactSelection, selection bool) ([]artifactCheck, error) {
	// Bound both aggregate I/O and the time spent on a list of offline hosts.
	// If the entire request expires do not commit a partial set of receipts.
	budget, stop := context.WithTimeout(q.Context(), 3*time.Minute)
	defer stop()
	select {
	case q.api.archiveSlots <- struct{}{}:
		defer func() { <-q.api.archiveSlots }()
	default:
		return nil, reject(429, "正在处理其他归档或校验，请稍后重试")
	}
	checks := make([]artifactCheck, len(s.Checks))
	for i, ev := range s.Checks {
		ctx, cancel := context.WithTimeout(budget, 90*time.Second)
		r := *q
		r.Request = q.Request.WithContext(ctx)
		checks[i] = r.probeArtifact(ev, s.Destinations, selection)
		cancel()
		if budget.Err() != nil {
			return nil, reject(504, "校验中断，请重新选择实例后再试")
		}
	}
	return checks, nil
}

func unavailableArtifactHost(err error) bool {
	var p *problem
	return errors.As(err, &p) && p.status == 400
}

func (q *request) artifactSelection(id, project string, instances, dest []string) (artifactSelection, error) {
	var s artifactSelection
	query := `select a.id,a.project_id,a.logical_artifact_id,a.server_id,a.registry_id,a.artifact_type,a.artifact_kind,
 a.storage_type,a.storage_key,a.archive_key,a.checksum,a.size_bytes,a.physical_json,a.physical_key,a.graph_run_id,
 a.pruned_at,a.archive_deleted_at,a.verified_at,a.temporary_root_id from artifacts a join projects p on p.id=a.project_id
 where p.deleted_at is null and a.lifecycle_state='ACTIVE'`
	var values []any
	if project != "" {
		query += " and a.project_id=? and a.id=? and a.temporary_root_id is null and a.pruned_at is null and a.archive_deleted_at is null"
		values = []any{project, id}
	} else {
		row, err := q.rows("select project_id,coalesce(logical_artifact_id,id) as logical from artifacts where id=? or logical_artifact_id=? order by case when id=? then 0 else 1 end,id limit 1", id, id, id)
		if err != nil {
			return s, err
		}
		if len(row) == 0 {
			return s, reject(404, "产物不存在")
		}
		s.Logical = field(row[0], "logical")
		query += " and a.project_id=? and coalesce(a.logical_artifact_id,a.id)=?"
		values = []any{row[0]["project_id"], s.Logical}
		if len(instances) > 0 {
			query += " and a.id in (" + q.listParam() + ")"
			values = append(values, encode(instances))
		}
	}
	rows, err := q.rows(query+" order by a.id", values...)
	if err != nil {
		return s, err
	}
	if len(instances) > 0 && len(rows) != len(instances) {
		return s, reject(400, "部分实物实例已失效或不属于该产物")
	}
	if len(dest) > 0 {
		s.Destinations, err = q.sshTargets(dest)
		if err != nil {
			if !unavailableArtifactHost(err) {
				return s, err
			}
			s.InvalidTargets = true
		}
	}
	for _, r := range rows {
		p, err := parseObject(r["physical_json"])
		if err != nil {
			return s, err
		}
		ev := artifactEvidence{Row: r, Physical: p}
		if server := field(p, "serverId"); server != "" {
			hosts, err := q.sshTargets([]string{server})
			if err != nil && !unavailableArtifactHost(err) {
				return s, err
			}
			if len(hosts) == 1 {
				ev.Host = hosts[0]
			}
		}
		registry := field(p, "registryId")
		if registry == "" && project != "" {
			registry = field(obj(p["publishedImage"]), "registryId")
		}
		if registry != "" {
			entries, err := q.rows(`select r.id,r.registry_url,r.credential_id,c.status,c.nonce from registries r left join credentials c on c.id=r.credential_id where r.id=?`, registry)
			if err != nil {
				return s, err
			}
			if len(entries) == 1 {
				ev.Registry = entries[0]
			}
		}
		s.Checks = append(s.Checks, ev)
	}
	return s, nil
}

func (q *request) probeArtifact(ev artifactEvidence, dest []sshTarget, selection bool) artifactCheck {
	r, p := ev.Row, ev.Physical
	if r["pruned_at"] != nil || r["archive_deleted_at"] != nil {
		return artifactMissing
	}
	if p == nil || (r["storage_type"] == "LOCAL_FILE" && p["location"] == "BUILDER_PATH" && p["kind"] == "DIRECTORY" && p["workspace"] != nil) {
		return q.probeArtifactArchive(r)
	}
	if r["artifact_kind"] != nil && r["artifact_kind"] != p["kind"] || r["server_id"] != nil && r["server_id"] != p["serverId"] {
		return artifactChanged
	}
	source := func() artifactCheck {
		if field(p, "serverId") != "" {
			if ev.Host.ID == "" {
				return artifactUnknown
			}
			if ev.Host.Fingerprint != field(p, "hostKeyFingerprint") {
				return artifactCheck{"CHANGED", "服务器 SSH 指纹与登记时不同"}
			}
		}
		switch p["location"] {
		case "REGISTRY":
			if r["registry_id"] != nil && r["registry_id"] != p["registryId"] || p["kind"] != "DOCKER_IMAGE" {
				return artifactChanged
			}
			return q.probeArtifactRegistry(ev.Registry, field(p, "registryId"), field(p, "imageReference"), field(p, "digest"))
		case "DOCKER_ENGINE":
			return q.probeArtifactImage(ev.Host, p, selection, false)
		case "SERVER_PATH", "BUILDER_PATH":
			if !slices.Contains([]string{"DIRECTORY", "FILE"}, field(p, "kind")) || !targetDigest.MatchString(field(p, "sha256")) {
				return artifactChanged
			}
			return q.probeArtifactPath(ev)
		}
		return artifactUnknown
	}()
	if !selection || p["location"] != "DOCKER_ENGINE" || !registeredArtifactImage(p) {
		return source
	}
	// The worker only fills a missing tag. A known-good source or registry
	// must never hide a conflicting (or uninspectable) destination tag.
	allCached := len(dest) > 0 && field(p, "serverId") != "" && field(p, "hostKeyFingerprint") != ""
	for _, host := range dest {
		local := source
		if host.ID != p["serverId"] {
			local = q.probeArtifactImage(host, p, true, true)
		}
		switch local {
		case artifactAvailable:
		case artifactMissing:
			allCached = false
		default:
			return local
		}
	}
	if allCached || source == artifactAvailable {
		return artifactAvailable
	}
	// A published digest can supply a missing image without a live source.
	if pub := obj(p["publishedImage"]); pub != nil && pub["registryUrl"] == ev.Registry["registry_url"] {
		mirror := q.probeArtifactRegistry(ev.Registry, field(pub, "registryId"), field(pub, "reference"), field(pub, "digest"))
		if mirror == artifactAvailable {
			return mirror
		}
	}
	return source
}
