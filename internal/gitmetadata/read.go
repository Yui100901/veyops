// Package gitmetadata reads version information without creating a worktree.
package gitmetadata

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing/client"
	format "github.com/go-git/go-git/v6/plumbing/format/config"
	"github.com/go-git/go-git/v6/plumbing/protocol/packp"
	"github.com/go-git/go-git/v6/plumbing/transport"
	githttp "github.com/go-git/go-git/v6/plumbing/transport/http"
)

type Repository struct{ URL, User, Password string }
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
	if remote.Password != "" {
		opts = append(opts, client.WithHTTPAuth(&githttp.BasicAuth{Username: remote.User, Password: remote.Password}))
	}
	f := git.FetchOptions{ClientOptions: opts, Depth: depth, Tags: git.NoTags, Filter: filter, RefSpecs: []config.RefSpec{config.RefSpec("+" + ref + ":refs/heads/metadata")}}
	e = origin.FetchContext(ctx, &f)
	if errors.Is(e, transport.ErrFilterNotSupported) {
		f.Filter = ""
		e = origin.FetchContext(ctx, &f)
	}
	if e != nil {
		return e
	}
	return visit(r)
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
