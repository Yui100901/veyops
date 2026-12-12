package control

import (
	"errors"
	"github.com/Yui100901/veyops/internal/archivefile"
	"os"
	"reflect"
	"regexp"
	"slices"

	"github.com/google/uuid"
)

var cleanupRequestKey = regexp.MustCompile("^[A-Za-z0-9_-]{1,120}$")

func (q *request) pruneArtifacts() (any, error) {
	b, err := q.body("artifactIds", "confirmed", "artifacts", "planDigest", "idempotencyKey")
	if err != nil {
		return nil, err
	}
	bad := reject(400, "请提交已预览的产物、计划摘要及幂等键")
	if len(b) == 2 && b["confirmed"] == true {
		var ids []string
		for _, v := range items(b["artifactIds"]) {
			id, _ := v.(string)
			if !catalogRunID.MatchString(id) || slices.Contains(ids, id) {
				return nil, bad
			}
			ids = append(ids, id)
		}
		if len(ids) < 1 || len(ids) > 50 {
			return nil, bad
		}
		return q.pruneArchives(ids)
	}
	digest, key := field(b, "planDigest"), field(b, "idempotencyKey")
	if len(b) != 3 || !targetDigest.MatchString(digest) || !cleanupRequestKey.MatchString(key) {
		return nil, bad
	}
	refs, err := cleanupRefs(items(b["artifacts"]))
	if err != nil {
		return nil, err
	}
	return q.write(admin, false, func(w *request) (any, error) { return w.confirmCleanup(refs, digest, key) })
}

func (q *request) lockCleanupRows(ids []string) error {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	for _, id := range ids {
		if _, err := q.exec("update artifacts set id=id where id=?", id); err != nil {
			return err
		}
	}
	return nil
}

func (q *request) confirmCleanup(refs []cleanupRef, digest, key string) (any, error) {
	if err := q.graphLock(); err != nil {
		return nil, err
	}
	requestKey := selectionHash([]string{q.user.ID, key})
	canonical := make([]string, 0, len(refs))
	for _, r := range refs {
		canonical = append(canonical, jsJSON([]any{r.artifact, optionalString(r.instance)}))
	}
	slices.Sort(canonical)
	requestHash := selectionHash([]any{digest, slices.Compact(canonical)})
	jobs, err := q.rows("select id,request_hash from artifact_cleanup_jobs where request_key=?", requestKey)
	if err != nil {
		return nil, err
	}
	if len(jobs) > 0 {
		if jobs[0]["request_hash"] != requestHash {
			return nil, reject(409, "清理幂等键已用于不同的计划")
		}
		return q.cleanupJobView(field(jobs[0], "id"), false)
	}
	stale := reject(409, "清理候选或保护状态已变化，请重新预览")
	check := func() ([]object, []object, error) {
		rows, err := q.cleanupRows(refs)
		if err != nil {
			return nil, nil, err
		}
		plan, err := q.cleanupPlan(rows)
		if err != nil {
			return nil, nil, err
		}
		if plan["planDigest"] != digest {
			return nil, nil, stale
		}
		if plan["eligibleCount"] == 0 {
			return nil, nil, reject(409, "所选产物均受保护或已清理")
		}
		return rows, plan["instances"].([]object), nil
	}
	_, items, err := check()
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, item := range items {
		if item["eligible"] == true {
			ids = append(ids, field(item, "instanceId"))
		}
	}
	if err = q.lockCleanupRows(ids); err != nil {
		return nil, err
	}
	rows, items, err := check()
	if err != nil {
		return nil, err
	}
	job, at := uuid.NewString(), now()
	_, err = q.exec(`insert into artifact_cleanup_jobs(id,request_key,request_hash,requested_by,authorized_by,created_at) values(?,?,?,?,?,?)`, job, requestKey, requestHash, q.user.ID, q.user.ID, at)
	if err != nil {
		return nil, err
	}
	r, err := q.exec("update artifacts set lifecycle_state='CLEANING' where id in ("+q.listParam()+") and lifecycle_state='ACTIVE'", encode(ids))
	if err != nil {
		return nil, err
	}
	if n, err := r.RowsAffected(); err != nil || n != int64(len(ids)) {
		return nil, stale
	}
	for i, item := range items {
		status := "RETAINED"
		var due any
		if item["eligible"] == true {
			status = "PENDING"
			due = at
		}
		group, _ := cleanupIdentity(rows[i])
		_, err = q.exec(`insert into artifact_cleanup_items(job_id,instance_id,artifact_id,group_key,action,status,reason,available_at,updated_at)
  values(?,?,?,?,?,?,?,?,?)`, job, item["instanceId"], item["artifactId"], group, item["action"], status, item["reason"], due, at)
		if err != nil {
			return nil, err
		}
	}
	if err = q.audit("artifact.cleanup.queue", "artifact-cleanup", job, object{"instanceIds": ids}); err != nil {
		return nil, err
	}
	return q.cleanupJobView(job, false)
}

func (q *request) pruneArchives(ids []string) (any, error) {
	at := now()
	choose := func(w *request) (any, error) {
		candidates, err := w.retentionGroups(at)
		if err != nil {
			return nil, err
		}
		var selected []*retentionGroup
		for _, g := range candidates {
			if slices.ContainsFunc(g.IDs, func(id string) bool { return slices.Contains(ids, id) }) {
				selected = append(selected, g)
			}
		}
		return selected, nil
	}
	snapshot, err := readSnapshot(admin, choose)(q)
	if err != nil {
		return nil, err
	}
	before := snapshot.([]*retentionGroup)
	// Read potentially large archives before taking any write lock.
	if len(before) > 0 {
		root, err := archivefile.Directory(taskLogDir(), "artifacts")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if root != nil {
			defer root.Close()
			for _, group := range before {
				size, _ := group.Size.(int64)
				if group.conflict {
					return nil, reject(409, "共享归档的校验信息不一致")
				}
				if _, err := q.measureRetired(root, group.key, group.digest, size); err != nil {
					return nil, reject(409, "待回收归档内容已变化，请检查后重试")
				}
			}
		}
	}
	ret, err := q.write(admin, false, func(w *request) (any, error) {
		if err := w.graphLock(); err != nil {
			return nil, err
		}
		var members []string
		for _, g := range before {
			members = append(members, g.IDs...)
		}
		if err = w.lockCleanupRows(members); err != nil {
			return nil, err
		}
		confirmed, err := choose(w)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(before, confirmed) {
			return nil, reject(409, "归档回收条件已变化，请刷新预览")
		}
		if len(members) > 0 {
			r, err := w.exec("update artifacts set pruned_at=? where id in ("+w.listParam()+") and pruned_at is null and lifecycle_state='ACTIVE'", at, encode(members))
			if err != nil {
				return nil, err
			}
			if n, err := r.RowsAffected(); err != nil || int(n) != len(members) {
				return nil, errors.New("archive selection changed")
			}
		}
		if err = w.audit("artifact.retention.prune", "artifact-retention", nil, object{"artifactIds": members}); err != nil {
			return nil, err
		}
		return members, nil
	})
	if err != nil {
		return nil, err
	}
	marked := ret.([]string)
	skipped := []string{}
	for _, id := range ids {
		if !slices.Contains(marked, id) {
			skipped = append(skipped, id)
		}
	}
	pruned, failed := []string{}, []string{}
	if len(marked) > 0 {
		// Mark first. A restart can resume any interrupted unlink using the same peer check.
		rows, err := q.rows("select id,storage_type,storage_key,archive_key,checksum,size_bytes from artifacts where id in ("+q.listParam()+")", encode(marked))
		if err != nil {
			return nil, err
		}
		_ = q.sweepRetired(rows, at)
		rows, err = q.rows("select id,archive_deleted_at from artifacts where id in ("+q.listParam()+") order by id", encode(marked))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			id := field(row, "id")
			if row["archive_deleted_at"] != nil {
				pruned = append(pruned, id)
			} else {
				failed = append(failed, id)
			}
		}
	}
	return object{"pruned": pruned, "failed": failed, "skipped": skipped}, nil
}
