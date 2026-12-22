package taskworker

import (
	"context"
	"maps"
	"net"
	"reflect"
	"slices"
	"strconv"

	"github.com/Yui100901/veyops/internal/targetgit"
	"github.com/Yui100901/veyops/internal/transport"
)

// A file binds the reviewed repository grant, immutable commit and only
// the keys for which that layer was the final writer. Never freeze values.
type GraphEnvironmentFile struct {
	Checkout GraphCheckout `json:"checkout"`
	Path     string        `json:"path"`
	Keys     []string      `json:"keys"`
}

func (s GraphSecrets) validFiles() bool {
	if len(s.Files) > 40 {
		return false
	}
	seen := map[string]bool{}
	for _, f := range s.Files {
		c := f.Checkout
		if c.ID == "" || c.Source.RepositoryID == "" || (c.Source.Access.CredentialID == "") != (c.Source.Access.CredentialNonce == "") {
			return false
		}
		if _, err := c.Command(); err != nil {
			return false
		}
		if file, err := targetgit.EnvironmentPath(f.Path); err != nil || file != f.Path {
			return false
		}
		for _, key := range f.Keys {
			if !targetgit.EnvironmentKey(key) || seen[key] || s.IDs[key] != "" {
				return false
			}
			seen[key] = true
		}
	}
	return true
}

// Check the file pin against the exact source used by checkout. An archived
// workspace supplies a unique commit for each referenced repository.
func (s GraphSecrets) MatchSources(sources []GraphCheckout, history *GraphHistory, variables map[string]any) bool {
	for _, f := range s.Files {
		if history == nil {
			if !slices.ContainsFunc(sources, func(c GraphCheckout) bool { return reflect.DeepEqual(c, f.Checkout) }) {
				return false
			}
		} else {
			count := 0
			for _, source := range history.Sources {
				if source.RepositoryID == f.Checkout.Source.RepositoryID {
					count++
					if source.CommitSHA != f.Checkout.Source.CommitSHA {
						return false
					}
				}
			}
			if count != 1 {
				return false
			}
		}
		for _, key := range f.Keys {
			if _, ok := variables[key]; ok {
				return false
			}
		}
	}
	return true
}

type graphResolvedEnvironment struct {
	protected []string
	temporary map[string]bool
	project   string
	files     []GraphEnvironmentFile
	values    map[string]string
}

// Fetch using the same SSH identity as the command but a separate clean
// session. Never pass application exports to Git or Git stderr to the log.
func (h *Host) readGraphEnvironment(ctx context.Context, t Target, env *graphResolvedEnvironment, check func(context.Context) error) (map[string]string, map[string]string, error) {
	values := maps.Clone(env.values)
	redact := maps.Clone(values)
	if len(env.files) == 0 {
		return values, redact, nil
	}
	if err := check(ctx); err != nil {
		return nil, nil, err
	}
	cred, err := h.queue.credential(ctx, t, h.vault)
	if err != nil {
		return nil, nil, ErrLease
	}
	c, _, err := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, cred)
	if err != nil {
		return nil, nil, ErrLease
	}
	defer c.Close()
	for i, f := range env.files {
		if err := check(ctx); err != nil {
			return nil, nil, err
		}
		if _, err := h.queue.credential(ctx, t, h.vault); err != nil {
			return nil, nil, ErrLease
		}
		remote, err := h.checkoutCredentials(ctx, env.project, t.ID, f.Checkout)
		if err != nil {
			return nil, nil, ErrLease
		}

		source := f.Checkout.Source
		loaded, err := targetgit.EnvironmentWithIdentity(c, source.Access.URL, remote.User, remote.Password, source.CommitSHA, f.Path, remote.SSH)
		if err != nil {
			return nil, nil, ErrLease
		}
		for _, key := range f.Keys {
			value, ok := loaded[key]
			if !ok {
				return nil, nil, ErrLease
			}
			values[key] = value
		}
		for key, value := range loaded {
			if value != "" {
				redact[strconv.Itoa(i)+":"+key] = value
			}
		}
	}
	return values, redact, nil
}
