package control

import (
	"crypto/hmac"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/archivefile"
	"github.com/Yui100901/veyops/internal/workspace"
)

func fileUnavailable(err error) artifactCheck {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return artifactMissing
	case errors.Is(err, fs.ErrInvalid):
		return artifactChanged
	default:
		return artifactUnknown
	}
}

func (q *request) probeArtifactArchive(r object) artifactCheck {
	key := storedArchiveName(field(r, "storage_type"), field(r, "storage_key"), field(r, "archive_key"))
	if key == "" {
		return artifactUnknown
	}
	digest := field(r, "checksum")
	length, _ := r["size_bytes"].(int64)
	if !artifactDigest.MatchString(digest) || length <= 0 {
		return artifactChanged
	}
	root, err := archivefile.Directory(taskLogDir(), "artifacts")
	if err != nil {
		return fileUnavailable(err)
	}
	defer root.Close()
	return q.measureArtifact(root, key, strings.ToLower(digest), length, false)
}

func (q *request) measureArtifact(root *os.Root, name, digest string, size int64, dir bool) artifactCheck {
	info, err := root.Lstat(name)
	if err != nil {
		return fileUnavailable(err)
	}
	if dir != info.IsDir() || !dir && (!info.Mode().IsRegular() || info.Size() != size) {
		return artifactChanged
	}
	var receipt workspace.Digest
	if dir {
		child, err := root.OpenRoot(name)
		if err != nil {
			return fileUnavailable(err)
		}
		defer child.Close()
		opened, err := child.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			return artifactChanged
		}
		receipt, err = workspace.DirectoryRoot(q.Context(), child, false, nil)
		if err != nil {
			return fileUnavailable(err)
		}
	} else {
		f, err := archivefile.Open(root, name)
		if err != nil {
			return fileUnavailable(err)
		}
		defer f.Close()
		receipt, err = workspace.File(q.Context(), f)
		if err != nil {
			return fileUnavailable(err)
		}
	}
	final, err := root.Lstat(name)
	if err != nil {
		return fileUnavailable(err)
	}
	if !os.SameFile(info, final) || !info.ModTime().Equal(final.ModTime()) || receipt.SHA256 != digest || receipt.SizeBytes != size {
		return artifactChanged
	}
	return artifactAvailable
}

func (q *request) probeArtifactPath(ev artifactEvidence) artifactCheck {
	p := ev.Physical
	if q.api.Vault == nil {
		return artifactUnknown
	}
	size, ok := p["sizeBytes"].(float64)
	if !ok || size < 0 || size > 1<<53-1 || float64(int64(size)) != size {
		return artifactChanged
	}
	receipt := field(p, "sha256") + ":" + strconv.FormatInt(int64(size), 10)
	if p["location"] == "SERVER_PATH" {
		if ev.Host.ID == "" || ev.Host.ID != p["serverId"] {
			return artifactChanged
		}
		return q.probeRemoteArtifact(ev, receipt)
	}
	if ev.Host.ID != "" || p["builderId"] != "manager" || p["workspace"] != nil {
		return artifactChanged
	}
	path := field(p, "path")
	instance := filepath.Base(filepath.Dir(path))
	if !catalogRunID.MatchString(instance) || !hmac.Equal([]byte(field(p, "ownerToken")), []byte(q.api.Vault.ArtifactOwner("manager", instance))) {
		return artifactChanged
	}
	base, err := filepath.Abs(taskLogDir())
	if err != nil {
		return artifactUnknown
	}
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		return fileUnavailable(err)
	}
	if path != filepath.Join(base, "artifact-objects", instance, "payload") {
		return artifactChanged
	}
	root, err := archivefile.Directory(base, "artifact-objects", instance)
	if err != nil {
		return fileUnavailable(err)
	}
	defer root.Close()
	for name, expected := range map[string]string{".owner": field(p, "ownerToken"), ".digest": receipt} {
		file, err := archivefile.Open(root, name)
		if err != nil {
			return artifactChanged
		}
		b, err := io.ReadAll(io.LimitReader(file, int64(len(expected)+1)))
		file.Close()
		if err != nil {
			return artifactUnknown
		}
		if !hmac.Equal([]byte(expected), b) {
			return artifactChanged
		}
	}
	return q.measureArtifact(root, "payload", field(p, "sha256"), int64(size), p["kind"] == "DIRECTORY")
}
