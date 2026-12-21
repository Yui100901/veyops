package taskworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
)

// AutomaticGraphEnabled applies the same deployment allowlist at preview and
// again in the worker. An existing trigger is not a grant to run on a host.
func AutomaticGraphEnabled(kind string) bool {
	for v := range strings.SplitSeq(os.Getenv("VEYOPS_AUTO_DELIVERY_TRIGGERS"), ",") {
		if strings.TrimSpace(v) == kind && kind != "" {
			return true
		}
	}
	return false
}

// CheckGraphAutomation revalidates the durable link, rule revision and both
// principals. Revocation after enqueue must fence subsequent remote writes.
func CheckGraphAutomation(ctx context.Context, tx *sql.Tx, runID string) error {
	var kind string
	if err := tx.QueryRowContext(ctx, "select coalesce(trigger_type,'MANUAL') from execution_flow_runs where id=$1", runID).Scan(&kind); err != nil {
		return err
	}
	if kind == "MANUAL" {
		return nil
	}
	if !AutomaticGraphEnabled(kind) {
		return ErrLease
	}
	var raw, revision string
	err := tx.QueryRowContext(ctx, `select t.config_json, e.rule_revision
 from execution_flow_runs r
 join execution_graph_trigger_event_runs l on l.run_id=r.id
 join execution_graph_trigger_events e on e.id=l.event_id and e.status='QUEUED'
 join execution_graph_triggers t on t.id=e.trigger_id and t.kind=r.trigger_type and t.enabled=1
 join users u on u.id=t.created_by and u.status='ACTIVE' and u.must_change_password=0 and u.role='ADMIN'
 join servers s on s.id=r.execution_server_id and s.is_active=1
 join credentials c on c.id=s.credential_id and c.status='ACTIVE' and c.nonce=s.automatic_execution_credential_nonce
 where r.id=$1 and r.project_id=t.project_id and t.flow_id=r.flow_id and t.version=r.version
 and e.graph_version=r.version and e.flow_id=r.flow_id and (t.kind='API' or t.created_by=r.created_by)`, runID).Scan(&raw, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLease
	}
	if err != nil {
		return err
	}
	var cfg struct {
		Revision, CredentialID, CredentialNonce, BuildApproval string
		BuildGrants                                            []json.RawMessage
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || revision == "" || cfg.Revision != revision {
		return ErrLease
	}
	if cfg.BuildApproval != "" || len(cfg.BuildGrants) > 0 {
		if cfg.BuildApproval == "" || len(cfg.BuildGrants) == 0 {
			return ErrLease
		}
		if err = checkBuildAccess(ctx, tx, runID, cfg.BuildApproval); err != nil {
			return err
		}
	}
	if kind == "WEBHOOK" {
		var valid bool
		if err = tx.QueryRowContext(ctx, `select exists(select 1 from credentials where id=$1 and nonce=$2 and status='ACTIVE' and type='CUSTOM_SECRET')`, cfg.CredentialID, cfg.CredentialNonce).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return ErrLease
		}
	}
	return nil
}
