// Package gitmetadata reads version information without creating a worktree.
package gitmetadata

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/Yui100901/veyops/internal/gitssh"
	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/client"
	format "github.com/go-git/go-git/v6/plumbing/format/config"
	"github.com/go-git/go-git/v6/plumbing/protocol/packp"
	"github.com/go-git/go-git/v6/plumbing/transport"
	githttp "github.com/go-git/go-git/v6/plumbing/transport/http"
)

type Repository struct {
	URL, User, Password string
	SSH                 *gitssh.Identity `json:"-"`
}
type Commit struct {
	SHA        string `json:"sha"`
	Subject    string `json:"subject"`
	AuthorName string `json:"authorName"`
	AuthoredAt string `json:"authoredAt"`
}

// bound each response, including hosts that cannot filter trees server-side.
type limitedTransport struct{}
type limitedBody struct {
	io.Reader
	io.Closer
}

func (limitedTransport) RoundTrip(q *http.Request) (*http.Response, error) {
	r, e := http.DefaultTransport.RoundTrip(q)
	if e != nil {
		return nil, e
	}
	const maxResponse = 64 << 20
	if r.ContentLength > maxResponse {
		r.Body.Close()
		return nil, errors.New("Git metadata response exceeds byte limit")
	}
	r.Body = limitedBody{io.LimitReader(r.Body, maxResponse), r.Body}
	return r, nil
}
func (remote Repository) read(ctx context.Context, sha, ref string, depth int, filter packp.Filter, visit func(*git.Repository) error) error {
	if remote.SSH == nil {
		u, err := url.Parse(remote.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
			return errors.New("Git metadata requires an explicit repository binding")
		}
	}
	dir, e := os.MkdirTemp("", "veyops-git-metadata-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	algorithm := format.SHA1
	if len(sha) == 64 {
		algorithm = format.SHA256
	}
	r, e := git.PlainInit(dir, true, git.WithObjectFormat(algorithm))
	if e != nil {
		return e
	}
	defer r.Close()
	origin, e := r.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{remote.URL}})
	if e != nil {
		return e
	}
	opts := []client.Option{client.WithRedirectPolicy(client.NoFollowRedirects), client.WithHTTPClient(&http.Client{Transport: limitedTransport{}})}
	if remote.SSH != nil {
		if !remote.SSH.Matches(remote.URL) || remote.Password != "" {
			return errors.New("Git SSH binding changed")
		}
		opts = append(opts, client.WithSSHAuth(remote.SSH), client.WithDialer(remote.SSH.Dial))
	} else if remote.Password != "" {
		opts = append(opts, client.WithHTTPAuth(&githttp.BasicAuth{Username: remote.User, Password: remote.Password}))
	}
	const dst = "refs/heads/metadata"
	f := git.FetchOptions{ClientOptions: opts, Depth: depth, Tags: git.NoTags, Filter: filter}
	if ref == sha {
		e = fetchPinned(ctx, r, origin, sha, dst, f)
	} else {
		f.RefSpecs = []config.RefSpec{config.RefSpec("+" + ref + ":" + dst)}
		e = origin.FetchContext(ctx, &f)
		if errors.Is(e, transport.ErrFilterNotSupported) {
			f.Filter = ""
			e = origin.FetchContext(ctx, &f)
		}
	}
	if e != nil {
		return e
	}
	return visit(r)
}

// A v0/v1 server can advertise the selected commit by name without allowing
// clients to fetch arbitrary object IDs. Never substitute the default branch.
func fetchPinned(ctx context.Context, repo *git.Repository, remote *git.Remote, sha, dst string, opts git.FetchOptions) error {
	opts.RefSpecs = []config.RefSpec{config.RefSpec("+" + sha + ":" + dst)}
	if err := remote.FetchContext(ctx, &opts); !errors.Is(err, git.ErrExactSHA1NotSupported) {
		return err
	}
	refs, err := remote.ListContext(ctx, &git.ListOptions{ClientOptions: opts.ClientOptions, PeelingOption: git.AppendPeeled})
	if err != nil {
		return err
	}
	want := plumbing.NewHash(sha)
	for _, ref := range refs {
		if ref.Type() != plumbing.HashReference || ref.Hash() != want {
			continue
		}
		name := ref.Name()
		if name.IsTag() {
			name = plumbing.ReferenceName(strings.TrimSuffix(name.String(), "^{}"))
		}
		if (!name.IsBranch() && !name.IsTag()) || name.Validate() != nil {
			continue
		}
		opts.RefSpecs = []config.RefSpec{config.RefSpec("+" + name.String() + ":" + dst)}
		if err := remote.FetchContext(ctx, &opts); err != nil {
			return err
		}
		// A ref can move between list and fetch. Resolve annotated tags to
		// the commit and compare even for full clones containing both objects.
		got, err := repo.ResolveRevision(plumbing.Revision(dst))
		if err != nil {
			return err
		}
		if *got != want {
			return errors.New("Git reference changed while fetching frozen commit")
		}
		return nil
	}
	return git.ErrExactSHA1NotSupported
}
func (remote Repository) History(ctx context.Context, branch, sha string, limit int) ([]Commit, error) {
	commits := []Commit{}
	err := remote.read(ctx, sha, "refs/heads/"+branch, limit, "tree:0", func(r *git.Repository) error {
		head, e := r.Reference("refs/heads/metadata", true)
		if e != nil {
			return e
		}
		if head.Hash().String() != sha {
			return errors.New("Git branch changed during metadata read")
		}
		it, e := r.Log(&git.LogOptions{From: head.Hash(), Order: git.LogOrderCommitterTime})
		if e != nil {
			return e
		}
		defer it.Close()
		for len(commits) < limit {
			c, e := it.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				return e
			}
			lines := strings.Split(strings.TrimSpace(c.Message), "\n")
			var subject []string
			for _, s := range lines {
				if strings.TrimSpace(s) == "" {
					break
				}
				subject = append(subject, strings.TrimSpace(s))
			}
			commits = append(commits, Commit{SHA: c.Hash.String(), Subject: remote.text(strings.Join(subject, " "), 500), AuthorName: remote.text(c.Author.Name, 200), AuthoredAt: c.Author.When.UTC().Format("2006-01-02T15:04:05.000Z")})
		}
		return nil
	})
	return commits, err
}
func (remote Repository) text(s string, limit int) string {
	if remote.Password != "" {
		s = strings.ReplaceAll(s, remote.Password, "[REDACTED]")
	}
	r := []rune(s)
	return string(r[:min(limit, len(r))])
}
