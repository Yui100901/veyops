package tasklog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"
)

// RetentionOwner marks history archived by policy. Its log files remain
// subject to the independent log policy, including after a worker restart.
const RetentionOwner = "task-log-policy:"

// Remove only generated task logs and image downloads, after the parent tombstone
// has been locked. An unrecognised entry preserves the directory for review.
func Remove(dir, id, key string, created int64) error {
	return removeOwned(dir, id, key, created, true)
}

// RemoveLogs preserves adjacent imports and downloadable image archives.
// It shares ownership, link and directory checks with explicit task removal.
func RemoveLogs(dir, id, key string, created int64) error {
	return removeOwned(dir, id, key, created, false)
}

func OwnedKey(id, key string, created int64) bool {
	date := time.UnixMilli(created).UTC()
	return serverID.MatchString(id) && fmt.Sprintf("logs/%04d/%02d/%s.log", date.Year(), date.Month(), id) == key
}

func removeOwned(dir, id, key string, created int64, archives bool) error {
	if !OwnedKey(id, key, created) {
		return errors.New("invalid owned log key")
	}
	p, _ := fileKey(key, "")
	root, e := openLogs(dir, false)
	if errors.Is(e, fs.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	defer root.Close()
	if e = ownedFile(root, p); e != nil {
		return e
	}
	owned := []string{}
	sub := p + ".targets"
	info, e := root.Lstat(sub)
	if e != nil && !errors.Is(e, fs.ErrNotExist) {
		return e
	}
	if e == nil {
		if !info.IsDir() {
			return errors.New("invalid target log directory")
		}
		d, e := root.Open(sub)
		if e != nil {
			return e
		}
		entries, e := d.ReadDir(-1)
		d.Close()
		if e != nil {
			return e
		}
		for _, v := range entries {
			name, ok := strings.CutSuffix(v.Name(), ".log")
			if !ok || !serverID.MatchString(name) {
				return errors.New("unexpected target log entry")
			}
			entry := path.Join(sub, v.Name())
			if e = ownedFile(root, entry); e != nil {
				return e
			}
			owned = append(owned, entry)
		}
		owned = append(owned, sub)
	}
	if archives {
		for _, suffix := range []string{".image.tar.gz.part", ".image.tar.gz", ".image-import.tar"} {
			archive := p + suffix
			// A crash during publication can leave both names pointing to the same file.
			if e = regularPath(root, archive); e != nil {
				return e
			}
			owned = append(owned, archive)
		}
	}
	owned = append(owned, p)
	for _, f := range owned {
		if e = root.Remove(f); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	return nil
}

func ownedFile(root *os.Root, p string) error {
	if e := regularPath(root, p); e != nil {
		return e
	}
	info, e := root.Lstat(p)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if !singleLink(root, p, info) {
		return errors.New("unsafe log link count")
	}
	return nil
}
