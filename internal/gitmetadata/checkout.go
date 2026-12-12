package gitmetadata

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"

	git "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/client"
	format "github.com/go-git/go-git/v6/plumbing/format/config"
	githttp "github.com/go-git/go-git/v6/plumbing/transport/http"
)

type CheckoutReceipt struct {
	CommitSHA string `json:"commitSha"`
	Subject   string `json:"subject"`
	Shallow   bool   `json:"shallow"`
}

// Checkout materializes only the commit frozen by the execution preview.
// The caller owns the parent directory. Never adopt an existing worktree.
func (remote Repository) Checkout(ctx context.Context, dir, sha string, full bool) (receipt CheckoutReceipt, err error) {
	u, e := url.Parse(remote.URL)
	if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return receipt, errors.New("invalid checkout URL")
	}
	if _, e = hex.DecodeString(sha); e != nil || (len(sha) != 40 && len(sha) != 64) {
		return receipt, errors.New("expected a complete commit ID")
	}
	if err = ctx.Err(); err != nil {
		return
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	alg := format.SHA1
	if len(sha) == 64 {
		alg = format.SHA256
	}
	r, err := git.PlainInit(dir, false, git.WithObjectFormat(alg))
	if err != nil {
		return
	}
	defer r.Close()
	origin := git.NewRemote(r.Storer, &config.RemoteConfig{Name: "origin", URLs: []string{remote.URL}})
	opts := []client.Option{client.WithRedirectPolicy(client.NoFollowRedirects), client.WithHTTPClient(&http.Client{})}
	if remote.Password != "" {
		opts = append(opts, client.WithHTTPAuth(&githttp.BasicAuth{Username: remote.User, Password: remote.Password}))
	}
	depth := 1
	if full {
		depth = 0
	}
	const checkoutRef = "refs/veyops/checkout"
	err = origin.FetchContext(ctx, &git.FetchOptions{ClientOptions: opts, Depth: depth, Tags: git.NoTags, RefSpecs: []config.RefSpec{config.RefSpec("+" + sha + ":" + checkoutRef)}})
	if err != nil {
		return
	}
	hash := plumbing.NewHash(sha)
	commit, err := r.CommitObject(hash)
	if err != nil {
		return
	}
	wt, err := r.Worktree()
	if err != nil {
		return
	}
	if err = wt.Checkout(&git.CheckoutOptions{Hash: hash}); err != nil {
		return
	}
	head, err := r.Head()
	if err != nil {
		return
	}
	if head.Hash() != hash {
		return receipt, errors.New("checked out commit differs from preview")
	}
	if err = r.Storer.RemoveReference(checkoutRef); err != nil {
		return
	}
	shallow, err := r.Storer.Shallow()
	if err != nil {
		return
	}
	if err = ctx.Err(); err != nil {
		return
	}
	var subject []string
	for _, line := range strings.Split(strings.TrimSpace(commit.Message), "\n") {
		if strings.TrimSpace(line) == "" {
			break
		}
		subject = append(subject, strings.TrimSpace(line))
	}
	return CheckoutReceipt{CommitSHA: hash.String(), Subject: remote.text(strings.Join(subject, " "), 500), Shallow: len(shallow) > 0}, nil
}
