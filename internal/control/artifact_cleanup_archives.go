package control

import (
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/archivefile"
)

type cleanupArchive struct {
	name   string
	info   os.FileInfo
	digest string
	size   int64
}

// A physical object and its optional archive can have different sets of peers.
func (q *request) archiveUsers(name string) ([]string, error) {
	rows, err := q.rows(`select id,storage_type,storage_key,archive_key from artifacts
 where lifecycle_state<>'DELETED' and archive_deleted_at is null and
 (archive_key=? or storage_key=? or storage_key like ? escape '!' or storage_key like ? escape '!')`,
		name, name, "%/"+name, "%\\"+name)
	if err != nil {
		return nil, err
	}
	var users []string
	for _, r := range rows {
		if _, key := cleanupIdentity(r); key == name {
			users = append(users, field(r, "id"))
		}
	}
	return users, nil
}

func (q *request) checkedArchives(ids []string, rows []object) ([]cleanupArchive, error) {
	var out []cleanupArchive
	checked := map[string]cleanupArchive{}
	for _, r := range rows {
		_, name := cleanupIdentity(r)
		if name == "" || r["archive_deleted_at"] != nil {
			continue
		}
		size, _ := r["size_bytes"].(int64)
		digest := strings.ToLower(field(r, "checksum"))
		if prior, ok := checked[name]; ok {
			if prior.digest != digest || prior.size != size {
				return nil, errCleanupClaim
			}
			continue
		}
		users, err := q.archiveUsers(name)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(users, func(id string) bool { return !slices.Contains(ids, id) }) {
			continue
		}
		root, err := archivefile.Directory(taskLogDir(), "artifacts")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		a := cleanupArchive{name: name, digest: digest, size: size}
		if err == nil {
			info, err := root.Lstat(name)
			if err == nil {
				a.info = info
				if size <= 0 || !artifactDigest.MatchString(digest) || q.measureArtifact(root, name, digest, size, false) != artifactAvailable {
					root.Close()
					return nil, errCleanupClaim
				}
			}
			root.Close()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		checked[name] = a
		out = append(out, a)
	}
	return out, nil
}

func (q *request) unlinkCheckedArchive(a cleanupArchive, ids []string, at int64) error {
	current, err := q.archiveUsers(a.name)
	if err != nil {
		return err
	}
	if len(current) == 0 || slices.ContainsFunc(current, func(id string) bool { return !slices.Contains(ids, id) }) {
		return nil
	}
	root, err := archivefile.Directory(taskLogDir(), "artifacts")
	if err == nil {
		defer root.Close()
		var info os.FileInfo
		info, err = root.Lstat(a.name)
		if err == nil {
			if a.info == nil || !info.Mode().IsRegular() || !os.SameFile(a.info, info) || a.size != info.Size() || !a.info.ModTime().Equal(info.ModTime()) {
				return errCleanupClaim
			}
			err = root.Remove(a.name)
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = q.exec("update artifacts set archive_deleted_at=? where id in ("+q.listParam()+")", at, encode(current))
	return err
}
