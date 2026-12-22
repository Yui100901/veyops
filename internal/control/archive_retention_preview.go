package control

import (
	"slices"

	"github.com/Yui100901/veyops/internal/artifactretention"
)

func (q *request) archiveRetentionPreview() (any, error) {
	return q.archiveCandidates(now())
}

// A finished subflow may have produced an output still in use by an active ancestor.
const busyArtifactProducers = `with recursive busy(id) as (
	select id from execution_flow_runs where status in (` + activeRuns + `,'NEEDS_ATTENTION')
	union select child.id from execution_flow_runs child join busy on busy.id=child.parent_run_id
)`

type retentionGroup struct {
	IDs         []string `json:"artifactIds"`
	Created     int64    `json:"createdAt"`
	Size        any      `json:"sizeBytes"`
	blocked     bool
	key, digest string
	conflict    bool
}

func (q *request) archiveCandidates(at int64) (any, error) {
	groups, err := q.retentionGroups(at)
	if err != nil {
		return nil, err
	}
	return object{"total": len(groups), "candidates": groups[:min(len(groups), 50)]}, nil
}
func (q *request) retentionGroups(at int64) ([]*retentionGroup, error) {
	policies, err := artifactretention.LoadPolicies(q.Context(), q.tx)
	if err != nil {
		return nil, err
	}
	rows, err := q.rows(busyArtifactProducers + ` select a.id,a.project_id,p.deleted_at,a.logical_artifact_id,a.service_id,a.pipeline_run_id,
		a.storage_type,a.storage_key,a.archive_key,a.registry_id,a.image_digest,a.pinned_at,a.pruned_at,
		a.checksum,a.size_bytes,a.created_at,b.environment_id,t.status,busy.id as busy_run
		from artifacts a join projects p on p.id=a.project_id left join pipeline_runs b on b.id=a.pipeline_run_id
		left join tasks t on t.id=b.task_id left join busy on busy.id=a.graph_run_id
		where (a.pruned_at is null or a.storage_type='REGISTRY_IMAGE') and a.physical_json is null
		and a.temporary_root_id is null and a.lifecycle_state='ACTIVE' order by a.created_at desc,a.id desc`)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []*retentionGroup{}, nil
	}
	protected, err := q.archiveProtectedIDs(rows)
	if err != nil {
		return nil, err
	}
	type digestKey struct{ registry, digest string }
	keyOf := func(r object) digestKey { return digestKey{field(r, "registry_id"), field(r, "image_digest")} }
	protectedDigests := map[digestKey]bool{}
	for _, r := range rows {
		if r["pinned_at"] != nil || protected[field(r, "id")] {
			protectedDigests[keyOf(r)] = true
		}
	}
	ranks := map[[2]string]map[string]int{}
	groups := map[string]*retentionGroup{}
	var ordered []*retentionGroup
	for _, r := range rows {
		service, env, run := field(r, "service_id"), field(r, "environment_id"), field(r, "pipeline_run_id")
		policy := policies.For(field(r, "project_id"), service, env)
		overCount := false
		if env != "" && run != "" && (r["status"] == "SUCCESS" || r["status"] == "PARTIAL_FAILED") {
			scope := [2]string{service, env}
			if ranks[scope] == nil {
				ranks[scope] = map[string]int{}
			}
			if ranks[scope][run] == 0 {
				ranks[scope][run] = len(ranks[scope]) + 1
			}
			overCount = int64(ranks[scope][run]) > policy.MaxBuilds
		}
		key := storedArchiveName(field(r, "storage_type"), field(r, "storage_key"), field(r, "archive_key"))
		if key == "" || r["pruned_at"] != nil {
			continue
		}
		created := r["created_at"].(int64)
		g := groups[key]
		if g == nil {
			g = &retentionGroup{key: key, digest: field(r, "checksum"), Created: created, Size: r["size_bytes"]}
			groups[key] = g
			ordered = append(ordered, g)
		}
		id := field(r, "id")
		g.IDs = append(g.IDs, id)
		if g.Size != r["size_bytes"] || g.digest != field(r, "checksum") {
			g.conflict = true
		}
		status := field(r, "status")
		if env == "" || status == "" || slices.Contains([]string{"PENDING", "RUNNING", "CANCEL_REQUESTED", "NEEDS_ATTENTION"}, status) ||
			r["pinned_at"] != nil || protected[id] || (field(r, "image_digest") != "" && protectedDigests[keyOf(r)]) ||
			(!overCount && created >= at-policy.MaxDays*86400000) {
			g.blocked = true
		}
	}
	candidates := []*retentionGroup{}
	for _, g := range slices.Backward(ordered) {
		if !g.blocked {
			candidates = append(candidates, g)
		}
	}
	return candidates, nil
}

func (q *request) archiveProtectedIDs(artifacts []object) (map[string]bool, error) {
	ids, err := q.deploymentAndTaskArtifacts()
	if err != nil {
		return nil, err
	}
	graphRefs, err := q.graphArtifactIDs(artifacts)
	if err != nil {
		return nil, err
	}
	for _, a := range artifacts {
		id := field(a, "id")
		if graphRefs[id] || graphRefs[field(a, "logical_artifact_id")] || a["busy_run"] != nil {
			ids[id] = true
		}
	}
	return ids, nil
}

func (q *request) graphArtifactIDs(artifacts []object) (map[string]bool, error) {
	graphRefs := map[string]bool{}
	projects := map[string]bool{}
	for _, a := range artifacts {
		projects[field(a, "project_id")] = a["deleted_at"] != nil
	}
	for project, archived := range projects {
		refs, err := q.graphAndRunRefs(referenceScope{project: project, mode: "remove", archived: archived})
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if ref["resourceType"] == "ARTIFACT" {
				graphRefs[field(ref, "resourceId")] = true
			}
		}
	}
	return graphRefs, nil
}

func (q *request) deploymentAndTaskArtifacts() (map[string]bool, error) {
	ids := map[string]bool{}
	tasks, err := q.rows("select payload_json from tasks where task_type in ('PIPELINE','GRAPH_MODULE','IMAGE_REBUILD') and status in ('PENDING','RUNNING','CANCEL_REQUESTED','NEEDS_ATTENTION')")
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		p, err := parseObject(t["payload_json"])
		if err != nil {
			return nil, err
		}
		for _, a := range items(at(p, "pipeline", "deploymentArtifacts")) {
			ids[field(obj(a), "id")] = true
		}
		ids[identity(at(p, "imageRebuild", "recipe", "workspaceArtifactId"))] = true
		ids[identity(at(p, "imageRebuild", "artifactId"))] = true
		ids[identity(at(p, "graphModule", "shell", "artifact", "instanceId"))] = true
		ids[identity(at(p, "simplifiedAction", "plan", "workspaceSource", "artifactId"))] = true
	}
	if err := q.protectNativeDelivery(ids, nil, now()); err != nil {
		return nil, err
	}
	return ids, q.protectArchiveDeployments(ids)
}

func (q *request) protectArchiveDeployments(ids map[string]bool) error {
	configs, err := q.rows("select release_policy_json from service_environment_configs where release_policy_json is not null")
	if err != nil {
		return err
	}
	pins := map[string]bool{}
	for _, c := range configs {
		p, err := parseObject(c["release_policy_json"])
		if err != nil {
			return err
		}
		pins[field(p, "pinnedDeploymentId")] = true
	}
	rows, err := q.rows(`select id,pipeline_run_id,release_scope_key,artifact_id,status,health_status,activated_at,previous_deployment_id,compose_release_json
		from deployment_records where activated_at is not null or status in ('SUCCESS','RUNNING','NEEDS_ATTENTION')
		order by coalesce(activated_at,started_at) desc nulls last,id desc`)
	if err != nil {
		return err
	}
	previous, pinnedRuns := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		if pins[field(r, "id")] {
			pinnedRuns[field(r, "pipeline_run_id")] = true
		}
		if r["status"] == "RUNNING" || r["status"] == "NEEDS_ATTENTION" {
			previous[field(r, "previous_deployment_id")] = true
		}
	}
	current, healthy := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		id, scope := field(r, "artifact_id"), field(r, "release_scope_key")
		protect := r["status"] == "RUNNING" || r["status"] == "NEEDS_ATTENTION" || (id != "" && previous[field(r, "id")])
		if r["activated_at"] != nil || r["status"] == "SUCCESS" {
			if id != "" && (scope == "" || !current[scope] || pinnedRuns[field(r, "pipeline_run_id")]) {
				protect = true
			}
			current[scope] = true
			if scope != "" && id != "" && r["status"] == "SUCCESS" && r["health_status"] == "HEALTHY" && !healthy[scope] {
				healthy[scope] = true
				protect = true
			}
		}
		if protect {
			ids[id] = true
			p, err := parseObject(r["compose_release_json"])
			if err != nil {
				return err
			}
			for _, image := range items(p["images"]) {
				ids[field(obj(image), "artifactId")] = true
			}
		}
	}
	return nil
}
