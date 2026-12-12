package control

import (
	"context"
	"reflect"
	"slices"
	"time"
)

type reclaimCheck struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	State string `json:"state"`
	Size  int64  `json:"size"`
}

type reclaimSource struct {
	evidence artifactEvidence
	check    reclaimCheck
}

func (q *request) reclaimFiles() (any, error) {
	t, err := q.dockerTarget()
	if err != nil {
		return nil, err
	}
	b, err := q.body("mount", "instances")
	if err != nil {
		return nil, err
	}
	mount := field(b, "mount")
	raw := items(b["instances"])
	if !validMountPath(mount) || len(raw) < 1 || len(raw) > 8 {
		return nil, reject(400, "请选择有效挂载点和 1 至 8 个产物实例")
	}
	var ids []string
	for _, v := range raw {
		id, _ := v.(string)
		if !catalogRunID.MatchString(id) || slices.Contains(ids, id) {
			return nil, reject(400, "产物实例无效或重复")
		}
		ids = append(ids, id)
	}
	release, ok := q.api.directoryScans.acquire(t.ID)
	if !ok {
		return nil, reject(503, "正在核实回收条件，请稍后重试")
	}
	defer release()
	return q.verifyReclaim(q.Context(), t, mount, ids)
}

func (q *request) reclaimSources(t sshTarget, mount string, ids []string) ([]reclaimSource, error) {
	if err := q.verifyDocker(t); err != nil {
		return nil, err
	}
	paths, _, err := q.registeredPaths(t, mount, map[string][]object{})
	if err != nil {
		return nil, err
	}
	refs := []cleanupRef{}
	byID := map[string]measuredPath{}
	for _, p := range paths {
		if p.instance != "" && p.size >= 0 && p.size <= 2<<20 && p.Kind == "ARTIFACT" && len(p.Links) == 1 && slices.Contains(ids, p.instance) {
			refs = append(refs, cleanupRef{p.instance, p.instance})
			byID[p.instance] = p
		}
	}
	if len(refs) == 0 {
		return []reclaimSource{}, nil
	}
	rows, err := q.cleanupRows(refs)
	if err != nil {
		return nil, err
	}
	plan, err := q.cleanupPlan(rows)
	if err != nil {
		return nil, err
	}
	entries := plan["instances"].([]object)
	out := []reclaimSource{}
	for i, row := range rows {
		id := field(row, "id")
		path := byID[id]
		physical, err := parseObject(row["physical_json"])
		if err != nil {
			return nil, err
		}
		if row["server_id"] != t.ID || row["storage_type"] != "REMOTE_FILE" || physical["sizeBytes"] != float64(path.size) || physical["path"] != path.Path {
			continue
		}
		item := reclaimSource{evidence: artifactEvidence{Host: t, Row: row, Physical: physical}, check: reclaimCheck{ID: id, Path: path.Path, Size: path.size}}
		if entries[i]["eligible"] != true || entries[i]["action"] != "REMOVE" {
			item.check.State = "PROTECTED"
		}
		out = append(out, item)
	}
	return out, nil
}

// Compute the protection decision on both sides of the SSH check. No database
// transaction or mount scan connection stays open while waiting for the file.
func (q *request) verifyReclaim(parent context.Context, t sshTarget, mount string, ids []string) ([]reclaimCheck, error) {
	ctx, stop := context.WithTimeout(parent, 12*time.Second)
	defer stop()
	r := *q
	r.Request = q.Request.WithContext(ctx)
	read := readSnapshot(operator, func(w *request) (any, error) { return w.reclaimSources(t, mount, ids) })
	start, err := read(&r)
	if err != nil {
		return nil, err
	}
	out := []reclaimCheck{}
	for _, item := range start.([]reclaimSource) {
		if item.check.State == "" {
			item.check.State = r.probeArtifact(item.evidence, nil, false).Status
		}
		out = append(out, item.check)
	}
	end, err := read(&r)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(start, end) {
		return nil, reject(409, "核对期间产物或保护条件已变化，请重新核对")
	}
	return out, nil
}
