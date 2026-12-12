package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Yui100901/veyops/internal/deliveryexec"
)

type GraphReview struct {
	Node  string `json:"nodeId"`
	Actor string `json:"actorId"`
	Hash  string `json:"hash"`
}

// Only an approval in this run from a still-authorized reviewer can unlock
// downstream work. The worker repeats the check after a queued delay.
func CheckGraphReviews(ctx context.Context, tx *sql.Tx, run string, reviews []GraphReview) error {
	for _, review := range reviews {
		var raw, configuration string
		err := tx.QueryRowContext(ctx, `select n.output_json,r.configuration_hash
			from execution_node_runs n join execution_flow_runs r on r.id=n.run_id
			join users u on u.id=$1 and u.role='ADMIN' and u.status='ACTIVE' and u.must_change_password=0
			where n.run_id=$2 and n.node_id=$3 and n.node_type='SOURCE_REVIEW'
			and n.status='SUCCESS' and n.output_json is not null`, review.Actor, run, review.Node).Scan(&raw, &configuration)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLease
		}
		if err != nil {
			return err
		}
		var out struct {
			ActorID, Decision, ScopeHash string
			Scope                        map[string]any
		}
		if json.Unmarshal([]byte(raw), &out) != nil || out.Decision != "APPROVE" || out.ActorID != review.Actor || out.ScopeHash != review.Hash || out.Scope["kind"] != "SOURCE_REVIEW" {
			return ErrLease
		}
		hash, err := deliveryexec.GateHash(run, review.Node, configuration, out.Scope)
		if err != nil || hash != review.Hash {
			return ErrLease
		}
	}
	return nil
}
