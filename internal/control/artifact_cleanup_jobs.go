package control

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const archiveUUID = "[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}"

var retentionArchiveName = regexp.MustCompile("(?i)^" + archiveUUID + "(-" + archiveUUID + ")?[.]tar([.]gz)?$")

func storedArchiveName(kind, storageKey, archiveKey string) string {
	switch kind {
	case "LOCAL_FILE":
		// Older installations recorded absolute POSIX and Windows paths.
		key := storageKey[strings.LastIndexAny(storageKey, "/\\")+1:]
		if strings.HasSuffix(key, ".tar.gz") && retentionArchiveName.MatchString(key) {
			return key
		}
	case "REMOTE_IMAGE", "LOCAL_IMAGE", "REGISTRY_IMAGE":
		if retentionArchiveName.MatchString(archiveKey) {
			return archiveKey
		}
	}
	return ""
}

func isManagedRetentionArchive(row object) bool {
	return storedArchiveName(field(row, "storage_type"), field(row, "storage_key"), field(row, "archive_key")) != ""
}

func exposeCleanupLocation(out, row object) (object, error) {
	raw := row["physical_json"]
	if raw == "" {
		raw = nil
	}
	physical, err := parseObject(raw)
	if err != nil {
		return nil, err
	}
	location := row["storage_type"]
	ownership := "EXTERNAL"
	if isManagedRetentionArchive(row) {
		location, ownership = "BUILDER_PATH", "MANAGED"
	}
	out["location"] = firstValue(physical["location"], location)
	out["ownership"] = firstValue(physical["owner"], ownership)
	if path, ok := physical["path"]; ok {
		out["path"] = path
	}
	return physical, nil
}

func (q *request) cleanupJob() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	return q.cleanupJobView(id, q.Method == http.MethodPost)
}
func (q *request) cleanupJobView(id string, retry bool) (any, error) {
	var err error
	if retry {
		if err = q.graphLock(); err != nil {
			return nil, err
		}
	}
	var created int64
	var owner *string
	err = q.row("select created_at,requested_by from artifact_cleanup_jobs where id=?", id).Scan(&created, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "清理任务不存在")
	}
	if err != nil {
		return nil, err
	}
	if retry {
		if err = q.retryCleanupItems(id); err != nil {
			return nil, err
		}
	}
	rows, err := q.rows(`select a.id as "instanceId",coalesce(a.logical_artifact_id,a.id) as "artifactId",a.server_id as "serverId",
 nullif(a.physical_json,'') as physical_json,a.archive_key,a.storage_key,a.storage_type,i.status,i.action,i.attempts,i.reason,i.available_at as "retryAt"
 from artifact_cleanup_items i join artifacts a on a.id=i.instance_id where i.job_id=? order by i.instance_id`, id)
	if err != nil {
		return nil, err
	}
	status := "COMPLETE"
	priority := map[string]int{"RUNNING": 3, "PENDING": 2, "RETRY": 1}
	for _, row := range rows {
		if _, err := exposeCleanupLocation(row, row); err != nil {
			return nil, err
		}
		for _, key := range []string{"physical_json", "archive_key", "storage_key", "storage_type"} {
			delete(row, key)
		}
		next := field(row, "status")
		if priority[next] > priority[status] {
			status = next
		}
	}
	return object{"id": id, "createdAt": created, "requestedBy": owner, "instances": rows, "status": status}, nil
}

func (q *request) retryCleanupItems(job string) error {
	at := now()
	rows, err := q.rows("update artifact_cleanup_items set status='PENDING',cycle_attempts=0,available_at=?,updated_at=? where job_id=? and status='RETRY' returning instance_id", at, at, job)
	if err != nil || len(rows) == 0 {
		return err
	}
	if _, err = q.exec("update artifact_cleanup_jobs set authorized_by=? where id=?", q.user.ID, job); err != nil {
		return err
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, field(r, "instance_id"))
	}
	slices.Sort(ids)
	return q.audit("artifact.cleanup.retry", "artifact-cleanup", job, object{"instanceIds": ids})
}
