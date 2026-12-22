package gitcheckout

import (
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Pointers are taken from Git blobs of the admitted commit. Never persist
// server-provided download actions, temporary authorizations or error bodies.
type LFSFile struct {
	Path       string `json:"path"`
	OID        string `json:"oid"`
	Size       int64  `json:"size"`
	PointerSHA string `json:"pointerSha"`
}

type LFS struct {
	Files []LFSFile `json:"files"`
}

const MaxLFSFiles = 128
const MaxLFSBytes = 512 << 20

var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (l *LFS) Bytes() int64 {
	var n int64
	for _, f := range l.Files {
		n += f.Size
	}
	return n
}

func (l *LFS) Valid() bool {
	if l == nil || len(l.Files) > MaxLFSFiles {
		return false
	}
	paths := map[string]bool{}
	sizes := map[string]int64{}
	for _, f := range l.Files {
		if !utf8.ValidString(f.Path) || len(f.Path) > 1024 || path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path ||
			strings.ContainsAny(f.Path, ":\\") || strings.ContainsFunc(f.Path, unicode.IsControl) ||
			!digest.MatchString(f.OID) || !digest.MatchString(f.PointerSHA) || f.Size < 0 || f.Size > MaxLFSBytes ||
			paths[strings.ToLower(f.Path)] {
			return false
		}
		for _, s := range strings.Split(f.Path, "/") {
			if s == "" || s == "." || s == ".." || strings.EqualFold(s, ".git") || strings.HasPrefix(strings.ToLower(s), ".veyops") {
				return false
			}
		}
		if n, ok := sizes[f.OID]; ok && n != f.Size {
			return false
		}
		sizes[f.OID] = f.Size
		paths[strings.ToLower(f.Path)] = true
	}
	return l.Bytes() <= MaxLFSBytes
}
