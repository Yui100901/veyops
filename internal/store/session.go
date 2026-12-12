package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/Yui100901/veyops/internal/store/litequery"
	"github.com/Yui100901/veyops/internal/store/pgquery"
)

type Actor struct {
	ID, Role           string
	MustChangePassword bool
}

func (s *Store) Session(ctx context.Context, token string) (Actor, error) {
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
	now := time.Now().UnixMilli()
	if s.Dialect == "postgres" {
		r, e := pgquery.New(s.DB).ResolveSession(ctx, pgquery.ResolveSessionParams{TokenHash: hash, ExpiresAt: now})
		return Actor{r.ID, r.Role, r.MustChangePassword == 1}, e
	}
	r, e := litequery.New(s.DB).ResolveSession(ctx, litequery.ResolveSessionParams{TokenHash: hash, ExpiresAt: now})
	return Actor{r.ID, r.Role, r.MustChangePassword == 1}, e
}
