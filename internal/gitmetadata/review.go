package gitmetadata

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/client"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
	githttp "github.com/go-git/go-git/v6/plumbing/transport/http"
	"github.com/google/uuid"
)

var (
	ErrReviewBase      = errors.New("review base changed")
	ErrReviewFile      = errors.New("review requires existing ordinary files")
	ErrReviewUnchanged = errors.New("review has no changes")
	ErrReviewPush      = errors.New("review branch receipt unconfirmed")
)

type ReviewFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Replace a pre-existing 100644 blob in the bare object database. Never
// check out a worktree or run repository filters, hooks or submodules.
func replaceReviewFile(r *git.Repository, root plumbing.Hash, name, content string) (plumbing.Hash, error) {
	tree, err := r.TreeObject(root)
	if err != nil || tree.Validate() != nil {
		return root, ErrReviewFile
	}
	part, rest, nested := strings.Cut(name, "/")
	if part == "" || part == "." || part == ".." {
		return root, ErrReviewFile
	}
	for i := range tree.Entries {
		e := &tree.Entries[i]
		if e.Name != part {
			continue
		}
		if nested {
			if e.Mode != filemode.Dir {
				return root, ErrReviewFile
			}
			e.Hash, err = replaceReviewFile(r, e.Hash, rest, content)
		} else {
			if e.Mode != filemode.Regular {
				return root, ErrReviewFile
			}
			if _, err := r.BlobObject(e.Hash); err != nil {
				return root, ErrReviewFile
			}
			blob := r.Storer.NewEncodedObject()
			blob.SetType(plumbing.BlobObject)
			blob.SetSize(int64(len(content)))
			w, err := blob.Writer()
			if err != nil {
				return root, err
			}
			_, writeErr := io.WriteString(w, content)
			if err = errors.Join(writeErr, w.Close()); err != nil {
				return root, err
			}
			hash, err := r.Storer.SetEncodedObject(blob)
			if err != nil {
				return root, err
			}
			e.Hash = hash
		}
		if err != nil {
			return root, err
		}
		encoded := r.Storer.NewEncodedObject()
		if err := tree.Encode(encoded); err != nil {
			return root, err
		}
		return r.Storer.SetEncodedObject(encoded)
	}
	return root, ErrReviewFile
}

type reviewTransport struct {
	check func() error
	url   string
}

func (t reviewTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		if r.URL.String() != t.url+"/git-receive-pack" {
			return nil, ErrReviewPush
		}
		if err := t.check(); err != nil {
			return nil, err
		}
	}
	return limitedTransport{}.RoundTrip(r)
}

// PushReview creates exactly one new branch. The remote advertisement must
// still contain the approved base and the new ref's old object ID must be zero.
func (remote Repository) PushReview(ctx context.Context, base, sha, id, title string, files []ReviewFile, check func() error) (string, error) {
	if u, err := uuid.Parse(id); err != nil || u.String() != id || len(sha) != 40 || len(files) == 0 || len(files) > 8 || check == nil || remote.User == "" || remote.Password == "" || plumbing.NewBranchReferenceName(base).Validate() != nil || strings.HasPrefix(strings.ToLower(base), "veyops-ai/") {
		return "", ErrReviewBase
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	branch := "veyops-ai/" + id
	ref := plumbing.NewBranchReferenceName(branch)
	var result string
	err := remote.read(ctx, sha, "refs/heads/"+base, 1, "", func(r *git.Repository) error {
		head, err := r.Reference("refs/heads/metadata", true)
		if err != nil || head.Hash().String() != sha {
			return ErrReviewBase
		}
		previous, err := r.CommitObject(head.Hash())
		if err != nil {
			return err
		}
		tree := previous.TreeHash
		for _, f := range files {
			if err = ctx.Err(); err != nil {
				return err
			}
			tree, err = replaceReviewFile(r, tree, f.Path, f.Content)
			if err != nil {
				return err
			}
		}
		if tree == previous.TreeHash {
			return ErrReviewUnchanged
		}
		who := object.Signature{Name: "VeyOps AI", Email: "veyops-ai@users.noreply.github.com", When: time.Now().UTC()}
		change := object.Commit{TreeHash: tree, ParentHashes: []plumbing.Hash{previous.Hash}, Message: title + "\n", Author: who, Committer: who}
		encoded := r.Storer.NewEncodedObject()
		if err := change.Encode(encoded); err != nil {
			return err
		}
		hash, err := r.Storer.SetEncodedObject(encoded)
		if err != nil {
			return err
		}
		if err := r.Storer.SetReference(plumbing.NewHashReference(ref, hash)); err != nil {
			return err
		}
		// In go-git an empty lease object ID refers to the local tracking
		// reference. Pin that reference to zero to enforce create-only.
		tracking := plumbing.ReferenceName("refs/remotes/origin/" + branch)
		if err := r.Storer.SetReference(plumbing.NewHashReference(tracking, plumbing.ZeroID(hash.Format()))); err != nil {
			return err
		}
		origin, err := r.Remote("origin")
		if err != nil {
			return err
		}
		opts := []client.Option{client.WithRedirectPolicy(client.NoFollowRedirects), client.WithHTTPClient(&http.Client{Transport: reviewTransport{check, remote.URL}}),
			client.WithHTTPAuth(&githttp.BasicAuth{Username: remote.User, Password: remote.Password})}
		if err := origin.PushContext(ctx, &git.PushOptions{ClientOptions: opts, RefSpecs: []config.RefSpec{config.RefSpec(ref.String() + ":" + ref.String())},
			RequireRemoteRefs: []config.RefSpec{config.RefSpec(sha + ":refs/heads/" + base)}, ForceWithLease: &git.ForceWithLease{RefName: ref}}); err != nil {
			return errors.Join(ErrReviewPush, err)
		}
		result = hash.String()
		return nil
	})
	return result, err
}
