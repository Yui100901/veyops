package control

import (
	"context"
	"errors"
	"os"

	"github.com/Yui100901/veyops/internal/archivefile"
)

// RetiredArchiveSweep resumes committed archive retirements in standalone serve.
// The single maintenance loop keeps a cursor so a protected or unreadable file
// cannot monopolize every batch. A restart can replay any batch.
func (a *API) RetiredArchiveSweep() func(context.Context, int64) error {
	after := ""
	return func(ctx context.Context, at int64) error {
		q := a.recoveryRequest(ctx)
		rows, err := q.rows(`select id,storage_type,storage_key,archive_key,checksum,size_bytes from artifacts
			where id>? and pruned_at is not null and archive_deleted_at is null
			and physical_json is null and lifecycle_state='ACTIVE' order by id limit 50`, after)
		if err != nil {
			return err
		}
		after = ""
		if len(rows) == 50 {
			after = field(rows[len(rows)-1], "id")
		}
		return q.sweepRetired(rows, at)
	}
}

func (q *request) sweepRetired(rows []object, at int64) error {
	ctx := q.Context()
	groups := map[string]map[string]bool{}
	samples := map[string]object{}
	for _, row := range rows {
		key := storedArchiveName(field(row, "storage_type"), field(row, "storage_key"), field(row, "archive_key"))
		if key == "" {
			continue
		}
		if groups[key] == nil {
			groups[key] = map[string]bool{}
			samples[key] = row
		}
		groups[key][field(row, "id")] = true
	}
	if len(groups) == 0 {
		return nil
	}
	root, err := archivefile.Directory(taskLogDir(), "artifacts")
	if err != nil {
		return err
	}
	defer root.Close()
	var firstError error
	for key, selected := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		size, _ := samples[key]["size_bytes"].(int64)
		a, err := q.measureRetired(root, key, field(samples[key], "checksum"), size)
		if err == nil {
			_, err = q.jobTransaction(func() (any, error) { return nil, q.removeRetiredArchive(root, a, selected, at) })
		}
		if firstError == nil {
			firstError = err
		}
	}
	return firstError
}

func (q *request) measureRetired(root *os.Root, key, digest string, size int64) (cleanupArchive, error) {
	a := cleanupArchive{name: key, digest: digest, size: size}
	info, err := root.Lstat(key)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if !info.Mode().IsRegular() || size <= 0 || !artifactDigest.MatchString(digest) || q.measureArtifact(root, key, digest, size, false) != artifactAvailable {
		return a, errors.New("retired archive identity mismatch")
	}
	a.info = info
	return a, nil
}
func (q *request) removeRetiredArchive(root *os.Root, a cleanupArchive, selected map[string]bool, at int64) error {
	key := a.name
	if err := q.graphLock(); err != nil {
		return err
	}
	// Include all peers, even physical instances not eligible for this sweep.
	rows, err := q.rows(`select id,storage_type,storage_key,archive_key,pruned_at,lifecycle_state,physical_json,checksum,size_bytes,pinned_at
		from artifacts where lifecycle_state<>'DELETED' and archive_deleted_at is null and
		(archive_key=? or storage_key=? or storage_key like ? escape '!' or storage_key like ? escape '!')`,
		key, key, "%/"+key, "%\\"+key)
	if err != nil {
		return err
	}
	var ids []string
	for _, row := range rows {
		if storedArchiveName(field(row, "storage_type"), field(row, "storage_key"), field(row, "archive_key")) != key {
			continue
		}
		if row["pruned_at"] == nil || row["pinned_at"] != nil || row["lifecycle_state"] == "CLEANING" {
			return nil
		}
		if a.info != nil && (field(row, "checksum") != a.digest || row["size_bytes"] != a.size) {
			return errors.New("retired peer identity mismatch")
		}
		id := field(row, "id")
		if selected[id] && row["physical_json"] == nil && row["lifecycle_state"] == "ACTIVE" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	info, err := root.Lstat(key)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// A prior process may have unlinked the file before its transaction committed.
	case err != nil:
		return err
	case a.info == nil || !info.Mode().IsRegular() || !os.SameFile(a.info, info) || a.size != info.Size() || !a.info.ModTime().Equal(info.ModTime()):
		return errors.New("unsafe retired artifact archive entry")
	default:
		if err := root.Remove(key); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_, err = q.exec("update artifacts set archive_deleted_at=? where id in ("+q.listParam()+")", at, encode(ids))
	return err
}
