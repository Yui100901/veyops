package runledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const SourcePrefix = "access:artifact-sources:"

// Delivery binds scoped reads to the exact revisions used at preview.
// An empty source revision denotes the legacy same-environment check.
// Updates rotate the revision even if a grant is restored unchanged.
type Delivery struct {
	ArtifactIDs         []string `json:"artifactIds"`
	Actor               string   `json:"actor"`
	Environment         string   `json:"environment"`
	EnvironmentRevision string   `json:"environmentRevision"`
	ScopeRevision       string   `json:"scopeRevision"`
	Sources             string   `json:"sources"`
}

func (d *Delivery) Check(ctx context.Context, db Reader) error {
	if d == nil {
		return nil
	}
	if d.Actor == "" || d.Environment == "" || d.ScopeRevision == "" || d.EnvironmentRevision == "" {
		return ErrGrant
	}
	var active bool
	if err := db.QueryRowContext(ctx, "select exists(select 1 from users where id=$1 and role='OPERATOR' and status='ACTIVE' and must_change_password=0)", d.Actor).Scan(&active); err != nil {
		return err
	}
	if !active {
		return ErrGrant
	}
	for _, id := range d.ArtifactIDs {
		if err := db.QueryRowContext(ctx, `select exists(select 1 from artifacts where id=$1 and lifecycle_state='ACTIVE'
			and temporary_root_id is null and pruned_at is null and archive_deleted_at is null
			and coalesce(verification_status,'NOT_CHECKED') in ('AVAILABLE','NOT_CHECKED'))`, id).Scan(&active); err != nil {
			return err
		}
		if !active {
			return ErrGrant
		}
	}
	for _, item := range []struct{ key, want string }{
		{"access:environment:" + d.Environment, d.EnvironmentRevision},
		{"access:user:" + d.Actor, d.ScopeRevision},
		{SourcePrefix + d.Environment, d.Sources},
	} {
		var raw string
		var row struct{ Revision string }
		err := db.QueryRowContext(ctx, "select value_json from system_settings where key=$1", item.key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			if item.want == "" {
				continue
			}
			return ErrGrant
		}
		if err != nil {
			return err
		}
		if json.Unmarshal([]byte(raw), &row) != nil || row.Revision == "" || row.Revision != item.want {
			return ErrGrant
		}
	}
	return nil
}
