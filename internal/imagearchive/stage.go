package imagearchive

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	MaxUpload       int64 = 2 << 30
	PreviewLifetime       = 30 * time.Minute
	ticketLimit           = 2 << 20
	prefix                = "image-imports"
)

var (
	ErrFull     = errors.New("暂存的镜像预览已满")
	ErrTooLarge = errors.New("镜像归档超过 2 GiB")
	ErrSpace    = errors.New("镜像暂存空间不足")
	ErrChanged  = errors.New("镜像归档已变更")
	admission   sync.Mutex
)

type Archive struct {
	Checksum  string  `json:"checksum"`
	SizeBytes int64   `json:"sizeBytes"`
	Images    []Image `json:"images"`
}

func previews(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err = root.Mkdir(prefix, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	info, err := root.Lstat(prefix)
	if err != nil || !info.IsDir() {
		return nil, ErrChanged
	}
	return root.OpenRoot(prefix)
}

func uploadKey(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s
}

// Sweep only generated names. A partial upload has no ticket yet and gets
// a longer grace period than a completed preview.
func sweep(root *os.Root, at time.Time) (int, error) {
	rows, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return 0, err
	}
	count := 0
	for _, row := range rows {
		id, suffix, ok := strings.Cut(row.Name(), ".")
		if !ok || !uploadKey(id) || (suffix != "tar" && suffix != "expanded" && suffix != "ticket") {
			continue
		}
		if suffix == "tar" {
			count++
		}
		info, e := row.Info()
		if e != nil || !info.Mode().IsRegular() {
			continue
		}
		ttl := 6 * time.Hour
		if suffix == "ticket" {
			ttl = PreviewLifetime
		}
		if at.Before(info.ModTime().Add(ttl)) {
			continue
		}
		if suffix == "ticket" {
			if e := root.Remove(id + ".tar"); e == nil {
				count--
			} else if !errors.Is(e, fs.ErrNotExist) {
				return 0, e
			}
		}
		if e := root.Remove(row.Name()); e != nil && !errors.Is(e, fs.ErrNotExist) {
			return 0, e
		}
		if suffix == "tar" {
			count--
		}
	}
	return count, nil
}

func Sweep(dir string, at time.Time) error {
	admission.Lock()
	defer admission.Unlock()
	root, err := previews(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = sweep(root, at)
	return err
}

func createUpload(root *os.Root, id string) (*os.File, error) {
	admission.Lock()
	defer admission.Unlock()
	count, err := sweep(root, time.Now())
	if err != nil {
		return nil, err
	}
	if count >= 16 {
		return nil, ErrFull
	}
	return root.OpenFile(id+".tar", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
}

// Receive retains exactly the uploaded bytes. A gzip expansion is used only
// for bounded random access to uncompressed tar members, then discarded.
func Receive(ctx context.Context, dir, id string, input io.Reader, budget int64) (Archive, error) {
	var result Archive
	if !uploadKey(id) {
		return result, ErrChanged
	}
	if budget <= 0 {
		return result, ErrSpace
	}
	root, err := previews(dir)
	if err != nil {
		return result, err
	}
	defer root.Close()
	f, err := createUpload(root, id)
	if err != nil {
		return result, err
	}
	keep := false
	defer func() {
		if !keep {
			root.Remove(id + ".tar")
		}
	}()
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(cancelReader{ctx, input}, min(budget, MaxUpload)+1))
	if err != nil {
		return result, err
	}
	if n > MaxUpload {
		return result, ErrTooLarge
	}
	if n > budget {
		return result, ErrSpace
	}
	if err = f.Sync(); err != nil {
		return result, err
	}
	result.SizeBytes = n
	result.Checksum = hex.EncodeToString(hash.Sum(nil))
	var magic [2]byte
	_, _ = f.ReadAt(magic[:], 0)
	src := f
	if magic == [2]byte{0x1f, 0x8b} {
		gz, e := gzip.NewReader(io.NewSectionReader(f, 0, n))
		if e != nil {
			return result, archiveError("gzip 镜像归档损坏")
		}
		defer gz.Close()
		expanded, e := root.OpenFile(id+".expanded", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return result, e
		}
		defer root.Remove(id + ".expanded")
		defer expanded.Close()
		limit := min(maxExpanded, budget-n)
		n, err = io.Copy(expanded, io.LimitReader(cancelReader{ctx, gz}, limit+1))
		if err != nil || n > maxExpanded {
			return result, archiveError("gzip 镜像归档损坏或展开内容过大")
		}
		if n > limit {
			return result, ErrSpace
		}
		src = expanded
	}
	result.Images, err = InspectSave(ctx, src, n)
	if err != nil {
		return result, err
	}
	keep = true
	return result, nil
}

func SaveTicket(dir, id, sealed string) error {
	if !uploadKey(id) || len(sealed) > ticketLimit {
		return ErrChanged
	}
	root, err := previews(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(id+".ticket", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.WriteString(sealed); err != nil {
		return err
	}
	return f.Sync()
}

func openRegular(root *os.Root, name string, limit int64) (*os.File, error) {
	st, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > limit {
		return nil, ErrChanged
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	current, err := f.Stat()
	if err != nil || !os.SameFile(st, current) {
		f.Close()
		return nil, ErrChanged
	}
	return f, nil
}

func Ticket(dir, id string) (string, error) {
	if !uploadKey(id) {
		return "", ErrChanged
	}
	root, err := previews(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	f, err := openRegular(root, id+".ticket", ticketLimit)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, ticketLimit+1))
	if err != nil || len(b) > ticketLimit {
		return "", ErrChanged
	}
	return string(b), nil
}

func Release(dir, id string) {
	if !uploadKey(id) {
		return
	}
	root, err := previews(dir)
	if err != nil {
		return
	}
	defer root.Close()
	if err := root.Remove(id + ".tar"); err == nil || errors.Is(err, fs.ErrNotExist) {
		root.Remove(id + ".ticket")
	}
}

func Verify(ctx context.Context, dir, id string, a Archive) (os.FileInfo, error) {
	if !uploadKey(id) || a.SizeBytes <= 0 || a.SizeBytes > MaxUpload {
		return nil, ErrChanged
	}
	root, err := previews(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := openRegular(root, id+".tar", a.SizeBytes)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(cancelReader{ctx, f}, a.SizeBytes+1))
	if err != nil {
		return nil, err
	}
	if n != a.SizeBytes || hex.EncodeToString(h.Sum(nil)) != a.Checksum {
		return nil, ErrChanged
	}
	return f.Stat()
}

// Link the verified file only after allocating a task. A rollback can remove
// its link while leaving the preview intact for another confirmation attempt.
func Retain(dir, id, task, key string, verified os.FileInfo) (func(), error) {
	if !uploadKey(id) || verified == nil {
		return nil, ErrChanged
	}
	folder, err := taskFolder(dir, task, key)
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dest := key + ".image-import.tar"
	if err = root.Link(prefix+"/"+id+".tar", dest); err != nil {
		return nil, err
	}
	st, err := folder.Lstat(path.Base(dest))
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(st, verified) {
		root.Remove(dest)
		return nil, ErrChanged
	}
	return func() {
		if r, err := os.OpenRoot(dir); err == nil {
			defer r.Close()
			if current, err := r.Lstat(dest); err == nil && os.SameFile(current, verified) {
				r.Remove(dest)
			}
		}
	}, nil
}

func ImportFailure(err error) string {
	var failure archiveError
	if errors.As(err, &failure) {
		return string(failure)
	}
	return "无法读取镜像归档，请核对文件内容和可用空间"
}
