package control

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

var artifactSourceCommit = regexp.MustCompile("(?i)^[a-f0-9]{40,64}$")
var artifactDigest = regexp.MustCompile("(?i)^[a-f0-9]{64}$")

type artifactDownload struct {
	file                        *os.File
	name, contentType, checksum string
	size                        int64
}

func (d artifactDownload) send(w http.ResponseWriter) {
	defer d.file.Close()
	w.Header().Set("Content-Type", d.contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(d.size, 10))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="`+d.name+`"`)
	if d.checksum != "" {
		w.Header().Set("X-Artifact-SHA256", d.checksum)
	}
	_, _ = io.CopyN(w, d.file, d.size)
}

func openStoredArchive(key string) (*os.File, error) {
	data, err := os.Open(taskLogDir())
	if err != nil {
		return nil, err
	}
	defer data.Close()
	dir, err := unix.Openat(int(data.Fd()), "artifacts", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dir)
	fd, err := unix.Openat(dir, key, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), key), nil
}

func (q *request) downloadArtifact() (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	var kind, storageKey, archiveKey, commit, checksum string
	var size sql.NullInt64
	err = q.row(`select storage_type,storage_key,coalesce(archive_key,''),coalesce(source_commit,''),coalesce(checksum,''),size_bytes
		from artifacts where id=? and pruned_at is null and lifecycle_state='ACTIVE' and temporary_root_id is null`, id).Scan(&kind, &storageKey, &archiveKey, &commit, &checksum, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, reject(404, "该产物没有可下载的归档")
	}
	if err != nil {
		return nil, err
	}
	key := storedArchiveName(kind, storageKey, archiveKey)
	if key == "" {
		return nil, reject(404, "该产物没有可下载的归档")
	}
	f, err := openStoredArchive(key)
	if err != nil {
		return nil, reject(404, "产物归档不存在")
	}
	handedOff := false
	defer func() {
		if !handedOff {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, reject(404, "产物归档不存在")
	}
	if size.Valid && size.Int64 != info.Size() {
		return nil, reject(409, "产物归档大小与记录不一致")
	}
	if artifactDigest.MatchString(checksum) {
		h := sha256.New()
		if _, err = io.Copy(h, f); err != nil {
			return nil, err
		}
		if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), checksum) {
			return nil, reject(409, "产物归档未通过完整性校验")
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	} else {
		checksum = ""
	}
	name := "veyops-"
	if artifactSourceCommit.MatchString(commit) {
		name += commit[:12] + "-"
	}
	ext, contentType := ".tar", "application/x-tar"
	if strings.HasSuffix(key, ".tar.gz") {
		ext, contentType = ".tar.gz", "application/gzip"
	}
	handedOff = true
	return artifactDownload{file: f, name: name + id + ext, contentType: contentType, size: info.Size(), checksum: checksum}, nil
}
