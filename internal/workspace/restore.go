package workspace

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const MaxRestore = 4 << 30

var invalidArchive = errors.New("历史工作区的内容、大小或路径与登记信息不一致")

// Restore extracts to a previously nonexistent directory below a private
// scratch path. Stored archives are read-only. Links are created last so
// they can never redirect a subsequent file write.
func Restore(ctx context.Context, src io.Reader, dir string, archive, tree Digest, links bool) error {
	if tree.SizeBytes < 0 || tree.SizeBytes > MaxRestore || archive.SizeBytes > MaxRestore {
		return invalidArchive
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	sum := sha256.New()
	input := &io.LimitedReader{R: cancellableReader{ctx, src}, N: MaxRestore + 1}
	gz, err := gzip.NewReader(io.TeeReader(input, sum))
	if err != nil {
		return invalidArchive
	}
	defer gz.Close()
	expanded := &io.LimitedReader{R: gz, N: MaxRestore + (256 << 20) + 1}
	reader := tar.NewReader(expanded)
	seen := map[string]bool{}
	pending := map[string]string{}
	var size int64
	for {
		h, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return invalidArchive
		}
		name := strings.TrimPrefix(strings.TrimSuffix(h.Name, "/"), "./")
		if name == "." && h.Typeflag == tar.TypeDir {
			continue
		}
		if !fs.ValidPath(name) || name == "." || strings.Contains(name, "\\") || !utf8.ValidString(name) || len(name) > 4096 || !filepath.IsLocal(filepath.FromSlash(name)) || seen[name] || len(seen) >= 200000 {
			return invalidArchive
		}
		seen[name] = true
		if err = root.MkdirAll(filepath.FromSlash(path.Dir(name)), 0755); err != nil {
			return invalidArchive
		}
		local := filepath.FromSlash(name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err = root.MkdirAll(local, 0755); err != nil {
				return invalidArchive
			}
		case tar.TypeReg:
			if h.Size < 0 || h.Size > tree.SizeBytes-size {
				return invalidArchive
			}
			f, err := root.OpenFile(local, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			n, copyErr := io.Copy(f, cancellableReader{ctx, reader})
			if err = errors.Join(copyErr, f.Chmod(fs.FileMode(h.Mode)&0777), f.Close()); err != nil {
				return err
			}
			if n != h.Size {
				return invalidArchive
			}
			size += n
		case tar.TypeSymlink:
			if !links || h.Linkname == "" || path.IsAbs(h.Linkname) || strings.Contains(h.Linkname, "\\") || !utf8.ValidString(h.Linkname) || !fs.ValidPath(path.Join(path.Dir(name), h.Linkname)) {
				return invalidArchive
			}
			pending[local] = filepath.FromSlash(h.Linkname)
		default:
			return invalidArchive
		}
	}
	// Verify the gzip trailer and refuse trailing non-padding data.
	var padding [32768]byte
	for {
		n, err := expanded.Read(padding[:])
		for _, b := range padding[:n] {
			if b != 0 {
				return invalidArchive
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return invalidArchive
		}
	}
	if expanded.N == 0 || input.N == 0 || size != tree.SizeBytes {
		return invalidArchive
	}
	if archive.SHA256 != "" && (archive.SizeBytes != MaxRestore+1-input.N || hex.EncodeToString(sum.Sum(nil)) != archive.SHA256) {
		return invalidArchive
	}
	for name, target := range pending {
		if err := root.Symlink(target, name); err != nil {
			return invalidArchive
		}
	}
	got, err := directoryRoot(ctx, root, false, nil, links)
	if err != nil || got != tree {
		return invalidArchive
	}
	return nil
}
