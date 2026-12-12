package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
)

// Files is a dedicated SFTP session rooted in an administrator-owned directory.
// Use WithFiles for each operation so cancellation cannot close a sibling's channel.
type Files struct {
	client *sftp.Client
	root   string
}

func WithFiles(ctx context.Context, client *SSHClient, base string, run func(*Files) error) error {
	if !path.IsAbs(base) || path.Clean(base) != base {
		return errors.New("invalid SFTP workspace")
	}
	s, e := client.NewSession()
	if e != nil {
		return e
	}
	defer s.Close()
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	stdin, e := s.StdinPipe()
	if e != nil {
		return e
	}
	stdout, e := s.StdoutPipe()
	if e != nil {
		return e
	}
	if e = s.RequestSubsystem("sftp"); e != nil {
		return e
	}
	c, e := sftp.NewClientPipe(stdout, stdin)
	if e != nil {
		return e
	}
	defer c.Close()
	real, e := c.RealPath(base)
	if e != nil || real != base {
		return errors.New("SFTP workspace must be canonical")
	}
	info, e := c.Lstat(base)
	if e != nil || !info.IsDir() {
		return errors.New("invalid SFTP workspace")
	}
	e = run(&Files{c, base})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return e
}
func (f *Files) scoped(rel string) (string, error) {
	if rel == "." || !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\:\x00") {
		return "", errors.New("expected a relative file path")
	}
	parent := path.Join(f.root, path.Dir(rel))
	real, e := f.client.RealPath(parent)
	if e != nil || real != parent {
		return "", errors.New("unsafe SFTP parent directory")
	}
	return path.Join(f.root, rel), nil
}

var ErrFileSize = errors.New("SFTP file exceeds the expected size")

func (f *Files) Read(rel string, w io.Writer, maxBytes int64) error {
	name, e := f.scoped(rel)
	if e != nil {
		return e
	}
	info, e := f.client.Lstat(name)
	if e != nil {
		return e
	}
	if info.Size() > maxBytes {
		return ErrFileSize
	}
	if maxBytes < 0 || !info.Mode().IsRegular() {
		return errors.New("invalid SFTP file type or size")
	}
	r, e := f.client.Open(name)
	if e != nil {
		return e
	}
	defer r.Close()
	opened, e := r.Stat()
	if e == nil && opened.Size() > maxBytes {
		return ErrFileSize
	}
	if e != nil || !opened.Mode().IsRegular() {
		return errors.New("SFTP file changed")
	}
	n, e := io.CopyN(w, r, maxBytes)
	if errors.Is(e, io.EOF) {
		return nil
	}
	if e != nil {
		return e
	}
	var extra [1]byte
	k, e := r.Read(extra[:])
	if k > 0 {
		return fmt.Errorf("%w: %d bytes", ErrFileSize, n)
	}
	if e == io.EOF {
		return nil
	}
	return e
}

// WriteNew publishes only a complete new file. A failed transfer removes its
// private staging file. Targets without the hardlink extension fail closed.
func (f *Files) WriteNew(rel string, r io.Reader, maxBytes int64) error {
	name, e := f.scoped(rel)
	if e != nil {
		return e
	}
	if maxBytes < 0 {
		return errors.New("invalid file size limit")
	}
	stage := path.Join(path.Dir(name), ".veyops-"+uuid.NewString()+".part")
	out, e := f.client.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if e != nil {
		return e
	}
	defer f.client.Remove(stage)
	if e = out.Chmod(0600); e != nil {
		out.Close()
		return e
	}
	_, e = io.CopyN(out, r, maxBytes)
	if e == nil {
		var extra [1]byte
		n, tail := io.ReadFull(r, extra[:])
		if n > 0 {
			e = errors.New("SFTP upload too large")
		} else if tail != io.EOF {
			e = tail
		}
	} else if errors.Is(e, io.EOF) {
		e = nil
	}
	if e = errors.Join(e, out.Close()); e != nil {
		return e
	}
	return f.client.Link(stage, name)
}
