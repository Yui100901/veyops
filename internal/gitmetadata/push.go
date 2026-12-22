package gitmetadata

import (
	"context"
	"errors"
	"strings"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
)

var ErrPushRange = errors.New("cannot verify push range")

// PushPaths compares trees only. A signed delivery can omit files or truncate
// its list of commits. Read the approved branch and check its head again.
// The first-parent union includes intermediate changes even when reverted.
// A merge contributes the changes it actually brings to that branch.
func (remote Repository) PushPaths(ctx context.Context, ref, head, before, after string) (map[string]bool, error) {
	if !strings.HasPrefix(ref, "refs/heads/") || len(head) != len(before) || len(head) != len(after) || len(head) != 40 && len(head) != 64 {
		return nil, ErrPushRange
	}
	paths := map[string]bool{}
	err := remote.read(ctx, head, ref, 129, "blob:none", func(repo *git.Repository) error {
		got, err := repo.Reference("refs/heads/metadata", true)
		if err != nil || got.Hash().String() != head {
			return ErrPushRange
		}
		c, err := repo.CommitObject(plumbing.NewHash(after))
		if err != nil || c.Hash.String() != after {
			return ErrPushRange
		}
		d := treeDelta{repo: repo, paths: paths, budget: 200000}
		for i := 0; i < 128; i++ {
			if c.Hash.String() == before {
				return nil
			}
			if strings.Trim(before, "0") == "" {
				// The first push to a new branch adds its entire snapshot.
				return d.compare(ctx, "", nil, c)
			}
			prev, err := c.Parent(0)
			if err != nil {
				return ErrPushRange
			}
			if err := d.compare(ctx, "", prev, c); err != nil {
				return err
			}
			c = prev
		}
		if c.Hash.String() != before {
			return ErrPushRange
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return paths, nil
}

type treeDelta struct {
	repo   *git.Repository
	paths  map[string]bool
	budget int
}

func (d *treeDelta) compare(ctx context.Context, prefix string, a, b *object.Commit) error {
	var old plumbing.Hash
	if a != nil {
		old = a.TreeHash
	}
	return d.walk(ctx, prefix, old, b.TreeHash, 0)
}

// Skip identical subtrees. Treat a rename as deletion and addition, including
// transitions from file to directory. Never dereference symlinks or gitlinks.
func (d *treeDelta) walk(ctx context.Context, prefix string, old, next plumbing.Hash, depth int) error {
	if old == next {
		return nil
	}
	if depth > 64 || len(prefix) > 4096 || ctx.Err() != nil {
		return ErrPushRange
	}
	entries := map[string][2]object.TreeEntry{}
	for side, hash := range []plumbing.Hash{old, next} {
		if hash.IsZero() {
			continue
		}
		tree, err := d.repo.TreeObject(hash)
		if err != nil || len(tree.Entries) > d.budget {
			return ErrPushRange
		}
		d.budget -= len(tree.Entries)
		for _, entry := range tree.Entries {
			pair := entries[entry.Name]
			if entry.Name == "" || entry.Name == "." || entry.Name == ".." || strings.Contains(entry.Name, "/") || !pair[side].Hash.IsZero() || entry.Hash.IsZero() {
				return ErrPushRange
			}
			pair[side] = entry
			entries[entry.Name] = pair
		}
	}
	for name, pair := range entries {
		if pair[0].Hash == pair[1].Hash && pair[0].Mode == pair[1].Mode {
			continue
		}
		path := prefix + name
		if len(path) > 4096 || ctx.Err() != nil {
			return ErrPushRange
		}
		var dirs [2]plumbing.Hash
		for i, entry := range pair {
			if entry.Mode == filemode.Dir {
				dirs[i] = entry.Hash
			} else if !entry.Hash.IsZero() {
				d.paths[path] = true
				if len(d.paths) > 10000 {
					return ErrPushRange
				}
			}
		}
		if err := d.walk(ctx, path+"/", dirs[0], dirs[1], depth+1); err != nil {
			return err
		}
	}
	return nil
}
