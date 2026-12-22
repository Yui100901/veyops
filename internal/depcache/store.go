package depcache

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
)

const Directory = "dependency-cache-v1"

var files sync.Mutex
var entryName = regexp.MustCompile("^([a-f0-9]{64})-([a-f0-9]{64})-([0-9]{1,14})-([a-f0-9]{64})[.]bin$")
var partial = regexp.MustCompile("^[a-f0-9-]{36}[.]part$")

type entry struct {
	name, bucket, key, hash string
	size, expires, created  int64
}

func open(dir string, create bool) (*os.Root, error) {
	base, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	if create {
		if err = base.Mkdir(Directory, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	info, err := base.Lstat(Directory)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, invalid
	}
	root, err := base.OpenRoot(Directory)
	if err != nil {
		return nil, err
	}
	same, err := root.Stat(".")
	if err != nil || !os.SameFile(info, same) {
		root.Close()
		return nil, invalid
	}
	return root, nil
}

// Scans only the managed flat directory. An unexpected file is never removed.
func entries(root *os.Root, bucket string, now int64, clean bool) ([]entry, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []entry
	for {
		names, err := f.Readdirnames(256)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			parts := entryName.FindStringSubmatch(name)
			if parts == nil && (!clean || !partial.MatchString(name)) || parts != nil && bucket != "" && bucket != parts[1] {
				continue
			}
			info, err := root.Lstat(name)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if parts == nil {
				if now-info.ModTime().UnixMilli() > (24 * time.Hour).Milliseconds() {
					_ = root.Remove(name)
				}
				continue
			}
			exp, err := strconv.ParseInt(parts[3], 10, 64)
			if err != nil {
				continue
			}
			if exp <= now {
				if clean {
					if err = root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
						return nil, err
					}
				}
				continue
			}
			out = append(out, entry{name, parts[1], parts[2], parts[4], info.Size(), exp, info.ModTime().UnixNano()})
		}
	}
	slices.SortFunc(out, func(a, b entry) int { return cmp.Compare(b.created, a.created) })
	return out, nil
}

func Sweep(dir string, now int64) error {
	files.Lock()
	defer files.Unlock()
	root, err := open(dir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = entries(root, "", now, true)
	return err
}

func Usage(dir, bucket string, now int64) int64 {
	if !digest.MatchString(bucket) {
		return 0
	}
	files.Lock()
	defer files.Unlock()
	root, err := open(dir, false)
	if err != nil {
		return 0
	}
	defer root.Close()
	items, _ := entries(root, bucket, now, false)
	var total int64
	for _, e := range items {
		total += e.size
	}
	return total
}

func (b Binding) Restore(dir string, m Manifest, now int64) (*os.File, int64, string) {
	if !b.Valid() || !m.Valid(b.Tool) {
		return nil, 0, "UNAVAILABLE"
	}
	if b.Mode != "USE" {
		return nil, 0, b.Mode
	}
	files.Lock()
	defer files.Unlock()
	root, err := open(dir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, "MISS"
	}
	if err != nil {
		return nil, 0, "UNAVAILABLE"
	}
	defer root.Close()
	items, err := entries(root, b.Bucket, now, false)
	if err != nil {
		return nil, 0, "UNAVAILABLE"
	}
	for _, e := range items {
		if e.key != b.Key(m.Key) {
			continue
		}
		if e.size > int64(b.MaxMiB)<<20 {
			return nil, 0, "MISS"
		}
		f, err := root.Open(e.name)
		if err != nil {
			return nil, 0, "UNAVAILABLE"
		}
		h := sha256.New()
		info, err := f.Stat()
		if err == nil && info.Mode().IsRegular() && info.Size() == e.size &&
			verify(io.TeeReader(io.LimitReader(f, e.size+1), h), b.Tool, m) == nil && hex.EncodeToString(h.Sum(nil)) == e.hash {
			if _, err = f.Seek(0, 0); err == nil {
				return f, e.size, "HIT"
			}
		}
		f.Close()
		_ = root.Remove(e.name)
		return nil, 0, "CORRUPT"
	}
	return nil, 0, "MISS"
}

type limitedWriter struct {
	out  io.Writer
	left int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		return 0, invalid
	}
	n, err := w.out.Write(p)
	w.left -= int64(n)
	return n, err
}

// Never hold the publication lock during SSH. Revalidate pins and size
// locally before the single rename. Concurrent readers keep their open fd.
func (b Binding) Save(dir string, m Manifest, now int64, receive func(io.Writer) error) (int64, error) {
	if !b.Valid() || b.Mode == "SKIP" || !m.Valid(b.Tool) {
		return 0, invalid
	}
	root, err := open(dir, true)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	tmp := uuid.NewString() + ".part"
	f, err := root.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	defer root.Remove(tmp)
	defer f.Close()
	limit := int64(b.MaxMiB) << 20
	sum := sha256.New()
	w := &limitedWriter{io.MultiWriter(f, sum), limit}
	if err = receive(w); err != nil {
		return 0, err
	}
	if _, err = f.Seek(0, 0); err != nil {
		return 0, err
	}
	if err = verify(f, b.Tool, m); err != nil {
		return 0, err
	}
	if err = f.Sync(); err != nil {
		return 0, err
	}
	if err = f.Close(); err != nil {
		return 0, err
	}
	files.Lock()
	defer files.Unlock()
	items, err := entries(root, b.Bucket, now, true)
	if err != nil {
		return 0, err
	}
	key := b.Key(m.Key)
	name := b.Bucket + "-" + key + "-" + strconv.FormatInt(now+int64(b.Days)*(24*time.Hour).Milliseconds(), 10) + "-" + hex.EncodeToString(sum.Sum(nil)) + ".bin"
	if err = root.Rename(tmp, name); err != nil {
		return 0, err
	}
	size := limit - w.left
	for _, e := range items {
		if e.name == name {
			continue
		}
		if e.key == key || e.size > w.left {
			if err = root.Remove(e.name); err != nil {
				return 0, err
			}
		} else {
			w.left -= e.size
		}
	}
	return size, nil
}
