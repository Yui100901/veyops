package gitmetadata

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
)

type EnvironmentFile struct {
	Path string   `json:"path"`
	Keys []string `json:"keys"`
}

var envPath = regexp.MustCompile(`^(?:[A-Za-z0-9_.-]+/)*\.env(?:\.[A-Za-z0-9_-]+)*$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// Ignore values, including continuation lines of quoted, multiline values.
func variableNames(s, secret string) []string {
	keys := []string{}
	seen := map[string]bool{}
	var quote byte
	for _, line := range strings.Split(s, "\n") {
		if quote != 0 {
			if strings.IndexByte(line, quote) >= 0 {
				quote = 0
			}
			continue
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !envName.MatchString(key) {
			continue
		}
		if !seen[key] && (secret == "" || !strings.Contains(key, secret)) && len(keys) < 100 {
			seen[key] = true
			keys = append(keys, key)
		}
		value = strings.TrimSpace(value)
		if len(value) > 0 && (value[0] == '\'' || value[0] == '"' || value[0] == '`') && strings.IndexByte(value[1:], value[0]) < 0 {
			quote = value[0]
		}
	}
	return keys
}
func (remote Repository) EnvironmentFiles(ctx context.Context, sha string) ([]EnvironmentFile, error) {
	files := []EnvironmentFile{}
	err := remote.read(ctx, sha, sha, 1, "", func(r *git.Repository) error {
		c, err := r.CommitObject(plumbing.NewHash(sha))
		if err != nil {
			return err
		}
		tree, err := c.Tree()
		if err != nil {
			return err
		}
		walk := object.NewTreeWalker(tree, true, nil)
		defer walk.Close()
		scanned, candidates := 0, 0
		for candidates < 20 {
			if err := ctx.Err(); err != nil {
				return err
			}
			path, entry, e := walk.Next()
			if e == io.EOF {
				return nil
			}
			if e != nil {
				return e
			}
			scanned += len(path) + 64
			if scanned > 2<<20 {
				return errors.New("metadata tree too large")
			}
			if len(path) > 300 || !envPath.MatchString(path) || (entry.Mode != filemode.Regular && entry.Mode != filemode.Executable) || remote.Password != "" && strings.Contains(path, remote.Password) {
				continue
			}
			candidates++
			blob, e := r.BlobObject(entry.Hash)
			if e != nil {
				return e
			}
			if blob.Size > 12<<10 {
				continue
			}
			rd, e := blob.Reader()
			if e != nil {
				return e
			}
			b, e := io.ReadAll(io.LimitReader(rd, (12<<10)+1))
			rd.Close()
			if e != nil {
				return e
			}
			if len(b) > 12<<10 || !utf8.Valid(b) || strings.ContainsFunc(string(b), func(r rune) bool { return r < 32 && r != '\r' && r != '\n' && r != '\t' }) {
				continue
			}
			files = append(files, EnvironmentFile{Path: path, Keys: variableNames(string(b), remote.Password)})
		}
		return nil
	})
	return files, err
}
