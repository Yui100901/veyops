// Package pgarchive relays a registered PostgreSQL archive between two pinned
// SSH hosts. The destination is a new file inside a caller-owned staging directory.
package pgarchive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
)

var ErrIntegrity = errors.New("PG_ARCHIVE_INTEGRITY")
var errTransfer = errors.New("PG_ARCHIVE_TRANSFER")
var digest = regexp.MustCompile("^[0-9a-f]{64}$")

type endpoint struct {
	ID, Host, Username, Fingerprint, Path string
	Port                                  int
	Secret                                map[string]string
}
type request struct {
	Source, Target endpoint
	Size           int64
	SHA256         string
}

func validPath(p string, target bool) bool {
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p || len(p) > 4096 || strings.ContainsAny(p, "\x00\r\n") {
		return false
	}
	dir, name := path.Dir(p), path.Base(p)
	if name == "archive" {
		stage := path.Base(dir)
		parent := path.Dir(dir)
		return strings.HasPrefix(stage, "veyops-pg-") && uuid.Validate(strings.TrimPrefix(stage, "veyops-pg-")) == nil && (parent == "/tmp" || path.Base(parent) == ".veyops-postgres")
	}
	return !target && path.Base(dir) == ".veyops-postgres" && strings.HasSuffix(name, ".dump") && uuid.Validate(strings.TrimSuffix(name, ".dump")) == nil
}

type byteCount int64

func (n *byteCount) Write(p []byte) (int, error) { *n += byteCount(len(p)); return len(p), nil }

func connect(ctx context.Context, t endpoint) (*transport.SSHClient, error) {
	if t.Host == "" || t.Port <= 0 || t.Port > 65535 || t.Username == "" || t.Fingerprint == "" {
		return nil, errTransfer
	}
	c, _, e := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, fmt.Sprint(t.Port)), User: t.Username, Fingerprint: t.Fingerprint}, t.Secret)
	return c, e
}
func Run(ctx context.Context, input io.Reader) error {
	raw, e := io.ReadAll(io.LimitReader(input, 256<<10+1))
	if e != nil || len(raw) > 256<<10 {
		return errTransfer
	}
	var r request
	if json.Unmarshal(raw, &r) != nil || r.Source.ID == "" || r.Target.ID == "" || r.Source.ID == r.Target.ID || !validPath(r.Source.Path, false) || !validPath(r.Target.Path, true) || r.Size <= 0 || r.Size > (1<<53)-1 || !digest.MatchString(r.SHA256) {
		return errTransfer
	}
	from, e := connect(ctx, r.Source)
	if e != nil {
		return errTransfer
	}
	defer from.Close()
	to, e := connect(ctx, r.Target)
	if e != nil {
		return errTransfer
	}
	defer to.Close()
	e = transport.WithFiles(ctx, from, path.Dir(r.Source.Path), func(src *transport.Files) error {
		return transport.WithFiles(ctx, to, path.Dir(r.Target.Path), func(dst *transport.Files) error {
			reader, writer := io.Pipe()
			defer reader.Close()
			done := make(chan error, 1)
			go func() {
				hash := sha256.New()
				var count byteCount
				e := src.Read(path.Base(r.Source.Path), io.MultiWriter(hash, &count, writer), r.Size)
				if errors.Is(e, transport.ErrFileSize) || (e == nil && (int64(count) != r.Size || hex.EncodeToString(hash.Sum(nil)) != r.SHA256)) {
					e = ErrIntegrity
				}
				writer.CloseWithError(e)
				done <- e
			}()
			// WriteNew links the destination only after EOF (including digest verification).
			e := dst.WriteNew(path.Base(r.Target.Path), reader, r.Size)
			reader.CloseWithError(e)
			sourceErr := <-done
			if errors.Is(sourceErr, ErrIntegrity) {
				return ErrIntegrity
			}
			return errors.Join(e, sourceErr)
		})
	})
	if errors.Is(e, ErrIntegrity) {
		return ErrIntegrity
	}
	if e != nil {
		return errTransfer
	}
	return nil
}
