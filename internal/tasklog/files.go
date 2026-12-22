// Package tasklog reads and writes the platform's existing byte-offset log files.
package tasklog

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

const Window = 256 << 10

var serverID = regexp.MustCompile("^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$")

type Chunk struct {
	Cleaned bool   `json:"cleaned,omitempty"`
	Content string `json:"content"`
	Next    int64  `json:"nextOffset"`
}

func fileKey(key, server string) (string, error) {
	if !fs.ValidPath(key) || !strings.HasPrefix(key, "logs/") || strings.ContainsAny(key, "\\:\x00") {
		return "", errors.New("invalid task log key")
	}
	key = strings.TrimPrefix(key, "logs/")
	if server == "" {
		return key, nil
	}
	if !serverID.MatchString(server) {
		return "", errors.New("invalid target log key")
	}
	return key + ".targets/" + server + ".log", nil
}
func Read(dir, key, server string, offset int64, complete bool) (Chunk, error) {
	return readChunk(dir, key, server, offset, complete, false)
}

// Tail returns the last 64 KiB of an aggregate task log for local diagnosis.
// The registered byte count can lag the file after an interrupted writer.
func Tail(dir, key string) (string, error) {
	out, err := readChunk(dir, key, "", 0, true, true)
	return out.Content, err
}

func readChunk(dir, key, server string, offset int64, complete, tail bool) (Chunk, error) {
	out := Chunk{Next: offset}
	if key == "" {
		return out, nil
	}
	p, e := fileKey(key, server)
	if e != nil {
		return out, e
	}
	root, e := openLogs(dir, false)
	if errors.Is(e, os.ErrNotExist) {
		return out, nil
	}
	if e != nil {
		return out, e
	}
	defer root.Close()
	if e := regularPath(root, p); e != nil {
		return out, e
	}
	f, e := root.Open(p)
	if errors.Is(e, os.ErrNotExist) {
		return out, nil
	}
	if e != nil {
		return out, e
	}
	defer f.Close()
	s, e := f.Stat()
	if e != nil {
		return out, e
	}
	if !s.Mode().IsRegular() {
		return out, errors.New("invalid task log")
	}
	if tail {
		offset = s.Size() - (64 << 10)
	}
	offset = min(max(offset, 0), s.Size())
	buf := make([]byte, min(int64(Window), s.Size()-offset))
	n, e := f.ReadAt(buf, offset)
	if e != nil && e != io.EOF {
		return out, e
	}
	buf = buf[:n]
	if (!complete || offset+int64(n) < s.Size()) && n > 0 {
		i := n - 1
		for i > 0 && !utf8.RuneStart(buf[i]) {
			i--
		}
		if !utf8.FullRune(buf[i:]) {
			buf = buf[:i]
		}
	}
	out.Content = string(bytes.ToValidUTF8(buf, []byte("�")))
	out.Next = offset + int64(len(buf))
	return out, nil
}
func Append(dir, key, server string, b []byte) (int64, error) {
	p, e := fileKey(key, server)
	if e != nil {
		return 0, e
	}
	root, e := openLogs(dir, true)
	if e != nil {
		return 0, e
	}
	defer root.Close()
	return appendFile(root, p, b)
}

// TargetWriter pins both validated files for the lifetime of an active target.
type TargetWriter struct {
	target, combined *os.File
}

func OpenTargetWriter(dir, key, server string) (*TargetWriter, error) {
	target, err := fileKey(key, server)
	if err != nil || server == "" {
		return nil, errors.New("invalid target log key")
	}
	root, err := openLogs(dir, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := openAppend(root, target)
	if err != nil {
		return nil, err
	}
	combined, err := openAppend(root, strings.TrimPrefix(key, "logs/"))
	if err != nil {
		f.Close()
		return nil, err
	}
	return &TargetWriter{f, combined}, nil
}

func (w *TargetWriter) Append(b []byte) (int64, error) {
	if _, err := w.target.Write(b); err != nil {
		return 0, err
	}
	if _, err := w.combined.Write(b); err != nil {
		return 0, err
	}
	s, err := w.combined.Stat()
	if err != nil {
		return 0, err
	}
	return s.Size(), nil
}
func (w *TargetWriter) Close() error { return errors.Join(w.target.Close(), w.combined.Close()) }
func openAppend(root *os.Root, p string) (*os.File, error) {
	if e := regularPath(root, p); e != nil {
		return nil, e
	}
	if e := root.MkdirAll(path.Dir(p), 0700); e != nil {
		return nil, e
	}
	return root.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
}
func appendFile(root *os.Root, p string, b []byte) (int64, error) {
	f, e := openAppend(root, p)
	if e != nil {
		return 0, e
	}
	_, e = f.Write(b)
	s, se := f.Stat()
	ce := f.Close()
	if e = errors.Join(e, se, ce); e != nil {
		return 0, e
	}
	return s.Size(), nil
}

func openLogs(dir string, write bool) (*os.Root, error) {
	base, e := os.OpenRoot(dir)
	if e != nil {
		return nil, e
	}
	defer base.Close()
	if write {
		if e = base.Mkdir("logs", 0700); e != nil && !errors.Is(e, os.ErrExist) {
			return nil, e
		}
	}
	info, e := base.Lstat("logs")
	if e != nil {
		return nil, e
	}
	if !info.IsDir() {
		return nil, errors.New("invalid log directory")
	}
	return base.OpenRoot("logs")
}
func regularPath(root *os.Root, p string) error {
	parts := strings.Split(p, "/")
	cur := ""
	for i, s := range parts {
		cur = path.Join(cur, s)
		info, e := root.Lstat(cur)
		if errors.Is(e, os.ErrNotExist) {
			return nil
		}
		if e != nil {
			return e
		}
		if i == len(parts)-1 && info.Mode().IsRegular() {
			return nil
		}
		if !info.IsDir() || i == len(parts)-1 {
			return errors.New("invalid log file type")
		}
	}
	return nil
}
