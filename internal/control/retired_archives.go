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
		rows, err := q.rows(`select id,storage_type,storage_key,archive_key from artifacts
			where id>? and pruned_at is not null and archive_deleted_at is null
			and physical_json is null and lifecycle_state='ACTIVE' order by id limit 50`, after)
		if err != nil {
			return err
		}
		groups := map[string]map[string]bool{}
		for _, row := range rows {
			key := storedArchiveName(field(row, "storage_type"), field(row, "storage_key"), field(row, "archive_key"))
			if key == "" {
				continue
			}
			if groups[key] == nil {
				groups[key] = map[string]bool{}
			}
			groups[key][field(row, "id")] = true
		}
		after = ""
		if len(rows) == 50 {
			after = field(rows[len(rows)-1], "id")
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
			_, err := q.jobTransaction(func() (any, error) {
				return nil, q.removeRetiredArchive(root, key, selected, at)
			})
			if firstError == nil {
				firstError = err
			}
		}
		return firstError
	}
}

func (q *request) removeRetiredArchive(root *os.Root, key string, selected map[string]bool, at int64) error {
	if err := q.graphLock(); err != nil {
		return err
	}
	// Include all peers, even physical instances not eligible for this sweep.
	rows, err := q.rows(`select id,storage_type,storage_key,archive_key,pruned_at,lifecycle_state,physical_json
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
		if row["pruned_at"] == nil || row["lifecycle_state"] == "CLEANING" {
			return nil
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
	case !info.Mode().IsRegular():
		return errors.New("unsafe retired artifact archive entry")
	default:
		if err := root.Remove(key); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_, err = q.exec("update artifacts set archive_deleted_at=? where id in ("+q.listParam()+")", at, encode(ids))
	return err
}
