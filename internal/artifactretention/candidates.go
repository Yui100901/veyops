// Package artifactretention selects physical instances for the existing guarded cleanup workflow.
package artifactretention

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"

	"github.com/Yui100901/veyops/internal/store"
)

//go:embed candidates.sql
var candidates string

type Cursor struct {
	CreatedAt int64  `json:"createdAt"`
	ID        string `json:"id"`
}
type Request struct {
	Now        int64
	Persistent bool
	After      *Cursor
}
type Ref struct {
	ArtifactID string `json:"artifactId"`
	InstanceID string `json:"instanceId"`
}
type Page struct {
	Refs  []Ref   `json:"refs"`
	After *Cursor `json:"after,omitempty"`
}
type Policy struct{ MaxBuilds, MaxDays int64 }

type Policies map[string]Policy

func LoadPolicies(ctx context.Context, tx *sql.Tx) (Policies, error) {
	rows, err := tx.QueryContext(ctx, "select key,value_json from system_settings where key='artifacts:retention' or key like 'artifacts:retention:%'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := Policies{"artifacts:retention": {20, 30}}
	for rows.Next() {
		var key, raw string
		var p Policy
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(raw), &p) != nil || p.MaxBuilds <= 0 || p.MaxDays <= 0 || p.MaxBuilds > 1000 || p.MaxDays > 3650 {
			return nil, errors.New("产物保留策略无效")
		}
		result[key] = p
	}
	return result, rows.Err()
}
func (policies Policies) For(project, service, env string) Policy {
	p := policies["artifacts:retention"]
	for _, key := range []string{"artifacts:retention:project:" + project, "artifacts:retention:service:" + service, "artifacts:retention:" + service + ":" + env} {
		if next, ok := policies[key]; ok {
			p = next
		}
	}
	return p
}

func Select(ctx context.Context, db *store.Store, in Request) (Page, error) {
	out := Page{Refs: []Ref{}}
	if in.Now <= 0 {
		return out, errors.New("保留清理时间无效")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	policies, err := LoadPolicies(ctx, tx)
	if err != nil {
		return out, err
	}
	cursor := Cursor{CreatedAt: -1}
	if in.After != nil {
		cursor = *in.After
	}
	persistent := 0
	if in.Persistent {
		persistent = 1
	}
	rows, err := tx.QueryContext(ctx, db.Bind(candidates, "persistent", "afterTime", "afterID"), persistent, cursor.CreatedAt, cursor.ID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref Ref
		var at, rank int64
		var project, service, env string
		var temp sql.NullString
		if err := rows.Scan(&ref.InstanceID, &ref.ArtifactID, &at, &project, &service, &env, &rank, &temp); err != nil {
			return out, err
		}
		if !temp.Valid {
			p := policies.For(project, service, env)
			if rank <= p.MaxBuilds && at >= in.Now-p.MaxDays*86400000 {
				continue
			}
		}
		out.Refs = append(out.Refs, ref)
		if len(out.Refs) == 50 {
			out.After = &Cursor{CreatedAt: at, ID: ref.InstanceID}
			break
		}
	}
	return out, rows.Err()
}
