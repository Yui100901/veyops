// Package workspace computes the persisted v1 identity of manager-side directory artifacts.
package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

type cancellableReader struct {
	ctx    context.Context
	source io.Reader
}

func (r cancellableReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.source.Read(p)
}

type Digest struct {
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"sizeBytes"`
}

func File(ctx context.Context, input io.Reader) (Digest, error) {
	h := sha256.New()
	n, err := io.Copy(h, cancellableReader{ctx, input})
	if err != nil {
		return Digest{}, err
	}
	return Digest{SHA256: hex.EncodeToString(h.Sum(nil)), SizeBytes: n}, nil
}

// Directory preserves the byte ordering and entry encoding used by the TypeScript
// collector. Export mode excludes control files and special entries before hashing.
func Directory(ctx context.Context, dir string, export bool, exclude []string) (Digest, error) {
	var result Digest
	info, err := os.Lstat(dir)
	if err != nil {
		return result, err
	}
	if !info.IsDir() {
		return result, fs.ErrInvalid
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return result, err
	}
	defer root.Close()
	return DirectoryRoot(ctx, root, export, exclude)
}

// DirectoryRoot hashes a directory already opened below a verified owner slot.
func DirectoryRoot(ctx context.Context, root *os.Root, export bool, exclude []string) (Digest, error) {
	return directoryRoot(ctx, root, export, exclude, false)
}
func directoryRoot(ctx context.Context, root *os.Root, export bool, exclude []string, links bool) (Digest, error) {
	buffer := make([]byte, 64<<10)
	var result Digest
	excluded := map[string]bool{}
	for _, v := range exclude {
		excluded[v] = true
	}
	var names []string
	err := fs.WalkDir(root.FS(), ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		base := path.Base(name)
		if !utf8.ValidString(name) {
			return fs.ErrInvalid
		}
		if export && (base == ".git" || base == ".veyops" || base == ".env" || strings.HasPrefix(base, ".env.") || excluded[name]) {
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !e.IsDir() && !e.Type().IsRegular() && !(links && e.Type()&os.ModeSymlink != 0) {
			if export {
				return nil
			}
			return fs.ErrInvalid
		}
		names = append(names, name)
		return nil
	})
	if err != nil {
		return result, err
	}
	slices.Sort(names)
	h := sha256.New()
	io.WriteString(h, "veyops-directory-v1\x00")
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		local := filepath.FromSlash(name)
		before, err := root.Lstat(local)
		if err != nil {
			return result, err
		}
		if before.IsDir() {
			fmt.Fprintf(h, "D\x00./%s\x00", name)
			continue
		}
		if links && before.Mode()&os.ModeSymlink != 0 {
			target, err := root.Readlink(local)
			if err != nil || filepath.IsAbs(target) {
				return result, fs.ErrInvalid
			}
			if _, err = root.Stat(local); err != nil {
				return result, err
			}
			fmt.Fprintf(h, "L\x00./%s\x00%s\x00", name, filepath.ToSlash(target))
			continue
		}
		if !before.Mode().IsRegular() {
			return result, fs.ErrInvalid
		}
		file, err := root.Open(local)
		if err != nil {
			return result, err
		}
		opened, err := file.Stat()
		if err != nil || !os.SameFile(before, opened) {
			file.Close()
			return result, fs.ErrInvalid
		}
		sum := sha256.New()
		n, err := io.CopyBuffer(sum, cancellableReader{ctx, file}, buffer)
		file.Close()
		if err != nil {
			return result, err
		}
		if n != before.Size() {
			return result, errors.New("artifact changed during verification")
		}
		fmt.Fprintf(h, "F\x00./%s\x00%x\x00%d\x00", name, sum.Sum(nil), n)
		result.SizeBytes += n
	}
	result.SHA256 = hex.EncodeToString(h.Sum(nil))
	return result, nil
}
