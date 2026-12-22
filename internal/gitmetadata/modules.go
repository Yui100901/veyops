package gitmetadata

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/Yui100901/veyops/internal/gitcheckout"
	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/format/config"
	"github.com/go-git/go-git/v6/plumbing/object"
)

var ErrModule = errors.New("submodule binding differs from the frozen gitlink")

// Never consult local git config or follow URL rewrite, relative, branch,
// update or include directives. The graph supplies every child URL.
func readModules(tree *object.Tree, requested map[string]string) (map[string]string, error) {
	f, err := tree.File(".gitmodules")
	if err != nil || f.Mode != filemode.Regular || f.Size <= 0 || f.Size > 64<<10 {
		return nil, ErrModule
	}
	input, err := f.Reader()
	if err != nil {
		return nil, ErrModule
	}
	defer input.Close()
	cfg := config.New()
	if config.NewDecoder(io.LimitReader(input, 64<<10)).Decode(cfg) != nil || len(cfg.Includes) != 0 || len(cfg.Sections) != 1 ||
		!cfg.Sections[0].IsName("submodule") || len(cfg.Sections[0].Options) > 0 {
		return nil, ErrModule
	}
	result := map[string]string{}
	for _, s := range cfg.Sections[0].Subsections {
		path := s.Option("path")
		url, ok := requested[path]
		if !ok {
			continue
		}
		if !gitcheckout.ValidPath(path) || result[path] != "" || len(s.OptionAll("path")) != 1 || len(s.OptionAll("url")) != 1 ||
			s.Option("url") != url || url == "" || s.HasOption("update") && s.Option("update") != "checkout" {
			return nil, ErrModule
		}
		folder := tree
		parts := strings.Split(path, "/")
		for _, part := range parts[:len(parts)-1] {
			e, err := folder.FindEntry(part)
			if err != nil || e.Mode != filemode.Dir {
				return nil, ErrModule
			}
			folder, err = folder.Tree(part)
			if err != nil || folder.Validate() != nil {
				return nil, ErrModule
			}
		}
		entry, err := folder.FindEntry(parts[len(parts)-1])
		if err != nil || entry.Mode != filemode.Submodule || entry.Hash.IsZero() {
			return nil, ErrModule
		}
		result[path] = entry.Hash.String()
	}
	if len(result) != len(requested) {
		return nil, ErrModule
	}
	return result, nil
}

func (remote Repository) Submodules(ctx context.Context, sha string, requested map[string]string) (map[string]string, error) {
	if len(requested) == 0 || len(requested) > gitcheckout.MaxModules {
		return nil, ErrModule
	}
	var result map[string]string
	err := remote.read(ctx, sha, sha, 1, "", func(repo *git.Repository) error {
		commit, e := repo.CommitObject(plumbing.NewHash(sha))
		if e != nil || commit.Hash.String() != sha {
			return ErrModule
		}
		tree, e := commit.Tree()
		if e != nil || tree.Validate() != nil {
			return ErrModule
		}
		result, e = readModules(tree, requested)
		return e
	})
	return result, err
}
