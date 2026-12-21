package runledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
)

const ResultPrefix = "deployment-result:"

// Result is written under the deployment lock. In particular, a later
// deployment cannot retroactively change the "before" values for this run.
type Result struct {
	Key              string `json:"key"`
	Applied          bool   `json:"applied"`
	Unknown          bool   `json:"unknown"`
	Verification     string `json:"verification"`
	VerificationNode string `json:"verificationNode,omitempty"`
	Previous         string `json:"previous,omitempty"`
	PreviousVerified string `json:"previousVerified,omitempty"`
	Restores         string `json:"restores,omitempty"`
	RevertedBy       string `json:"revertedBy,omitempty"`
	Inputs           string `json:"inputs,omitempty"`
}

func ReadResult(ctx context.Context, db Reader, run string) (Result, error) {
	var result Result
	if run == "" {
		return result, nil
	}
	var raw string
	err := db.QueryRowContext(ctx, "select value_json from system_settings where key=$1", ResultPrefix+run).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal([]byte(raw), &result); err != nil {
		return result, err
	}
	if result.Key == "" {
		return result, ErrUnknown
	}
	return result, nil
}
func (r Result) save(ctx context.Context, tx *sql.Tx, run string, now int64) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `insert into system_settings(key,value_json,updated_at)values($1,$2,$3)
 on conflict(key) do update set value_json=excluded.value_json,updated_at=excluded.updated_at`, ResultPrefix+run, string(raw), now)
	return err
}

// Compare all physical versions. A common name, a newer build, an empty
// selection or a partial match cannot establish a rollback.
func inputSignature(ctx context.Context, tx *sql.Tx, run string) (string, error) {
	var raw string
	if err := tx.QueryRowContext(ctx, "select inputs_json from execution_flow_runs where id=$1", run).Scan(&raw); err != nil {
		return "", err
	}
	var snapshot struct {
		Simplified struct {
			ArtifactInputs  []struct{ ArtifactID, Fingerprint string }
			WorkspaceSource struct{ ArtifactID string }
			Sources         []json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		return "", err
	}
	s := snapshot.Simplified
	if len(s.ArtifactInputs) == 0 || s.WorkspaceSource.ArtifactID != "" || len(s.Sources) > 0 {
		return "", nil
	}
	parts := make([]string, 0, len(s.ArtifactInputs))
	for _, i := range s.ArtifactInputs {
		if i.ArtifactID == "" || i.Fingerprint == "" {
			return "", nil
		}
		parts = append(parts, Hash([]string{i.ArtifactID, i.Fingerprint}))
	}
	sort.Strings(parts)
	return Hash(parts), nil
}

// Complete records what was actually written separately from verification.
// A failed check on a known write leaves that write current. An interrupted
// write makes the current version unknown and retains the last verified run.
func (f Fence) Complete(ctx context.Context, tx *sql.Tx, run string, now int64, wrote, unknown bool, status, check string) (Result, error) {
	r := Result{Key: f.Key, Applied: wrote && !unknown, Unknown: unknown, VerificationNode: f.Verification}
	switch {
	case f.Verification == "":
		r.Verification = "UNCONFIGURED"
	case unknown:
		r.Verification = "UNKNOWN"
	case !wrote:
		r.Verification = "NOT_RUN"
	case check == "SUCCESS":
		r.Verification = "PASSED"
	case check == "FAILED" || check == "PARTIAL_FAILED":
		r.Verification = "FAILED"
	case check == "TIMED_OUT":
		r.Verification = "TIMED_OUT"
	default:
		r.Verification = "UNKNOWN"
	}
	state, err := Read(ctx, tx, f.Key)
	if err != nil {
		return r, err
	}
	if state.Owner != run {
		if wrote || unknown {
			return r, ErrChanged
		}
		return r, nil
	}
	r.Previous, r.PreviousVerified = state.Applied, state.Verified
	if r.Applied {
		if r.Inputs, err = inputSignature(ctx, tx, run); err != nil {
			return r, err
		}
	}
	verified := r.Verification == "PASSED" && status == "SUCCESS"
	if verified && r.Inputs != "" && state.Applied != "" {
		previous, err := ReadResult(ctx, tx, state.Applied)
		if err != nil {
			return r, err
		}
		if previous.Key == f.Key && previous.Inputs != "" && previous.Inputs != r.Inputs {
			for _, id := range []string{state.Verified, previous.PreviousVerified} {
				if id == "" || id == state.Applied {
					continue
				}
				prior, err := ReadResult(ctx, tx, id)
				if err != nil {
					return r, err
				}
				if prior.Key == f.Key && prior.Inputs == r.Inputs && prior.Verification == "PASSED" {
					r.Restores = id
					previous.RevertedBy = run
					if err = previous.save(ctx, tx, state.Applied, now); err != nil {
						return r, err
					}
					break
				}
			}
		}
	}
	if err = r.save(ctx, tx, run, now); err != nil {
		return r, err
	}
	return r, f.Finish(ctx, tx, run, now, wrote, unknown, verified)
}
