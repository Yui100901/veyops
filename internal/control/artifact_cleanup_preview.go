package control

import (
	"slices"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

type cleanupRef struct{ artifact, instance string }

// Recompute the digest at confirmation. Keep the deterministic serialized field
// order, omitted reason, explicit nulls and unmodified physical_json bytes.
type cleanupDigestEntry struct {
	ID       string `json:"id"`
	Key      string `json:"key"`
	Action   string `json:"action"`
	Eligible bool   `json:"eligible"`
	Reason   string `json:"reason,omitempty"`
	Physical any    `json:"physical"`
	Checksum any    `json:"checksum"`
	Archive  any    `json:"archive"`
}

func cleanupRefs(input []any) ([]cleanupRef, error) {
	if len(input) < 1 || len(input) > 50 {
		return nil, reject(400, "请选择 1 到 50 个产物")
	}
	var refs []cleanupRef
	for _, value := range input {
		o := obj(value)
		ref := cleanupRef{field(o, "artifactId"), field(o, "instanceId")}
		_, specified := o["instanceId"]
		if !known(o, "artifactId", "instanceId") || !buildFilterID(ref.artifact) ||
			specified && !buildFilterID(ref.instance) {
			return nil, reject(400, "无效的产物或实例 ID")
		}
		refs = append(refs, ref)
	}
	return refs, nil
}
func (q *request) cleanupRows(refs []cleanupRef) ([]object, error) {
	var ids []string
	for _, ref := range refs {
		ids = append(ids, ref.artifact)
		if ref.instance != "" {
			ids = append(ids, ref.instance)
		}
	}

	// A temporary workspace is busy if any descendant is active. For a
	// producer, the opposite direction matters (see busyArtifactProducers).
	rows, err := q.rows(busyArtifactProducers+`, busy_roots(id) as (
		select id from execution_flow_runs where status in (`+activeRuns+`,'NEEDS_ATTENTION')
		union select r.parent_run_id from execution_flow_runs r join busy_roots x on x.id=r.id where r.parent_run_id is not null
	)
	select a.id,a.logical_artifact_id,a.server_id,a.project_id,p.deleted_at,a.storage_type,a.storage_key,
		a.archive_key,a.archive_deleted_at,a.physical_key,a.physical_json,a.checksum,a.size_bytes,a.artifact_kind,a.graph_run_id,a.lifecycle_state,a.pruned_at,a.pinned_at,
		busy.id as busy_run,busy_roots.id as busy_root,t.status as task_status
	from artifacts a left join projects p on p.id=a.project_id
	left join pipeline_runs b on b.id=a.pipeline_run_id left join tasks t on t.id=b.task_id
	left join busy on busy.id=a.graph_run_id left join busy_roots on busy_roots.id=a.temporary_root_id
	where a.id in (`+q.listParam()+`) or a.logical_artifact_id in (`+q.listParam()+`)
	order by a.id limit 501`, encode(ids), encode(ids))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var selected []object
	for _, ref := range refs {
		found := false
		for _, row := range rows {
			id := field(row, "id")
			if (id != ref.artifact && row["logical_artifact_id"] != ref.artifact) ||
				(ref.instance != "" && ref.instance != id) {
				continue
			}
			found = true
			if !seen[id] {
				seen[id] = true
				selected = append(selected, row)
			}
		}
		if !found {
			return nil, reject(404, "未找到所选产物或实例")
		}
	}
	if len(rows) > 500 {
		return nil, reject(400, "请分批清理所选产物实例")
	}
	order := collate.New(language.AmericanEnglish)
	slices.SortFunc(selected, func(a, b object) int { return order.CompareString(field(a, "id"), field(b, "id")) })
	return selected, nil
}

func cleanupIdentity(row object) (string, string) {
	archive := storedArchiveName(field(row, "storage_type"), field(row, "storage_key"), field(row, "archive_key"))
	if key := field(row, "physical_key"); key != "" {
		return "physical:" + key, archive
	}
	if archive != "" {
		return "archive:" + archive, archive
	}
	return "reference:" + field(row, "id"), ""
}

type cleanupPeers struct {
	ids      []string
	cleaning bool
}

func (q *request) cleanupPeerGroups(selected []object) (map[string]cleanupPeers, error) {
	var physical, archives []string
	for _, row := range selected {
		if key := field(row, "physical_key"); key != "" {
			physical = append(physical, key)
		} else if _, archive := cleanupIdentity(row); archive != "" {
			archives = append(archives, archive)
		}
	}
	groups := map[string]cleanupPeers{}
	add := func(key string, row object) {
		group := groups[key]
		group.ids = append(group.ids, field(row, "id"))
		group.cleaning = group.cleaning || row["lifecycle_state"] == "CLEANING"
		groups[key] = group
	}
	if len(physical) > 0 {
		rows, err := q.rows(`select id,physical_key,lifecycle_state from artifacts
			where lifecycle_state<>'DELETED' and physical_key in (`+q.listParam()+`)`, encode(physical))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			add("physical:"+field(row, "physical_key"), row)
		}
	}
	if len(archives) > 0 {
		// Legacy storage keys may be absolute paths from either platform.
		// A peer with a physical key still protects its own archived copy.
		rows, err := q.rows(`with wanted(name) as (`+q.listParam()+`)
			select id,lifecycle_state,storage_type,storage_key,archive_key from artifacts
			where lifecycle_state<>'DELETED' and archive_deleted_at is null
			and (archive_key in (select name from wanted) or storage_key in (select name from wanted)
			or exists(select 1 from wanted where storage_key like '%/'||name escape '!' or storage_key like '%\'||name escape '!'))`, encode(archives))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if _, archive := cleanupIdentity(row); archive != "" {
				add("archive:"+archive, row)
			}
		}
	}
	return groups, nil
}

func cleanupBlockReason(row object, cleaning bool, protected, graph map[string]bool) string {
	id := field(row, "id")
	switch {
	case row["lifecycle_state"] != "ACTIVE" || (row["pruned_at"] != nil && row["storage_type"] != "REGISTRY_IMAGE"):
		return "实例已清理或正在处理"
	case row["pinned_at"] != nil:
		return "实例已固定保留"
	case cleaning:
		return "共享实物正在清理"
	case protected[id]:
		return "活动部署、回滚基线或执行任务引用了实例"
	case graph[id] || graph[field(row, "logical_artifact_id")]:
		return "已发布的图或在途运行引用了产物"
	case row["busy_root"] != nil:
		return "临时产物的根运行或子流仍在进行"
	case row["busy_run"] != nil || slices.Contains([]string{"PENDING", "RUNNING", "CANCEL_REQUESTED", "NEEDS_ATTENTION"}, field(row, "task_status")):
		return "生产任务或所属执行流仍在进行"
	case field(row, "physical_json") != "" && field(row, "physical_key") == "":
		return "缺少可核对的实物身份"
	}
	return ""
}

func (q *request) artifactCleanupPreview() (any, error) {
	body, err := q.body("artifacts")
	if err != nil {
		return nil, err
	}
	refs, err := cleanupRefs(items(body["artifacts"]))
	if err != nil {
		return nil, err
	}
	rows, err := q.cleanupRows(refs)
	if err != nil {
		return nil, err
	}
	return q.cleanupPlan(rows)
}

func (q *request) cleanupPlan(rows []object) (object, error) {
	protected, err := q.deploymentAndTaskArtifacts()
	if err != nil {
		return nil, err
	}
	graph, err := q.graphArtifactIDs(rows)
	if err != nil {
		return nil, err
	}
	peers, err := q.cleanupPeerGroups(rows)
	if err != nil {
		return nil, err
	}

	entries := make([]cleanupDigestEntry, len(rows))
	eligible := map[string]bool{}
	for i, row := range rows {
		id := field(row, "id")
		key, archive := cleanupIdentity(row)
		reason := cleanupBlockReason(row, peers[key].cleaning, protected, graph)
		entries[i] = cleanupDigestEntry{ID: id, Key: key, Eligible: reason == "", Reason: reason, Physical: row["physical_json"], Checksum: row["checksum"]}
		if archive != "" {
			entries[i].Archive = archive
		}
		if reason == "" {
			eligible[id] = true
		}
	}

	// A pinned or otherwise blocked peer must protect the shared object,
	// even when every instance was included in the request.
	instances := make([]object, len(rows))
	for i, row := range rows {
		entry := &entries[i]
		shared := slices.ContainsFunc(peers[entry.Key].ids, func(id string) bool { return !eligible[id] })
		out := object{"artifactId": firstValue(row["logical_artifact_id"], row["id"]), "instanceId": entry.ID,
			"status": row["lifecycle_state"], "serverId": row["server_id"], "eligible": entry.Eligible}
		physical, err := exposeCleanupLocation(out, row)
		if err != nil {
			return nil, err
		}
		canRemove := physical["owner"] == "MANAGED" || (field(row, "physical_json") == "" && entry.Archive != nil)
		entry.Action = "REMOVE"
		if !canRemove || shared {
			entry.Action = "DETACH"
			if entry.Reason == "" {
				if shared {
					entry.Reason = "共享实物将保留"
				} else {
					entry.Reason = "只解除外部引用"
				}
			}
		}
		out["action"] = entry.Action
		if entry.Reason != "" {
			out["reason"] = entry.Reason
		}
		instances[i] = out
	}
	return object{"instances": instances, "eligibleCount": len(eligible), "planDigest": selectionHash(entries)}, nil
}
