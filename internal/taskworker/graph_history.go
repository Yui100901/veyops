package taskworker

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"

	"github.com/Yui100901/veyops/internal/secrets"
)

// GraphHistory deliberately has no physical path, owner token or credential.
// The command digest covers both the version and the original provenance.
type GraphHistory struct {
	ManagerArchive bool                 `json:"managerArchive,omitempty"`
	SourcePin      string               `json:"sourcePin,omitempty"`
	Kind           string               `json:"kind"`
	ArtifactID     string               `json:"artifactId"`
	RunID          string               `json:"runId"`
	CreatedAt      int64                `json:"createdAt"`
	Size           int64                `json:"sizeBytes"`
	ServerID       string               `json:"serverId"`
	HostKey        string               `json:"hostKeyFingerprint"`
	Fingerprint    string               `json:"fingerprint"`
	Sources        []GraphHistorySource `json:"sources"`
}

type GraphHistorySource struct {
	RepositoryID string `json:"repositoryId"`
	Ref          string `json:"ref,omitempty"`
	CommitSHA    string `json:"commitSha"`
	Path         string `json:"checkoutPath,omitempty"`
}

func (w *GraphHistory) Valid(t Target) bool {
	return w != nil && w.Kind == "HISTORICAL" && validPathID(w.ArtifactID) && validPathID(w.RunID) &&
		graphChecksum.MatchString(w.Fingerprint) &&
		(w.ManagerArchive && w.ServerID == "" && w.HostKey == "" && w.SourcePin == "" || !w.ManagerArchive && validGraphSource(t, w.ServerID, w.HostKey, w.SourcePin))
}

// A path artifact alone is not enough. A historical workspace must be an
// independent whole-directory snapshot produced by a successful project run.
func GraphWorkspaceVersion(ctx context.Context, tx *sql.Tx, vault *secrets.Vault, project, id string) (*GraphHistory, GraphPhysical, error) {
	var empty GraphPhysical
	if tx == nil || vault == nil || !validPathID(id) {
		return nil, empty, errGraphPath
	}
	w, p, err := managerHistory(ctx, tx, vault, project, id)
	if err == sql.ErrNoRows {
		w, p, err = remoteHistory(ctx, tx, vault, project, id)
	}
	if err != nil {
		return nil, empty, err
	}
	rows, err := tx.QueryContext(ctx, `select repository_id,commit_sha,coalesce(git_ref,''),coalesce(path,'') from artifact_sources where artifact_id=$1 order by position`, id)
	if err != nil {
		return nil, empty, err
	}
	defer rows.Close()
	for rows.Next() {
		var s GraphHistorySource
		if err := rows.Scan(&s.RepositoryID, &s.CommitSHA, &s.Ref, &s.Path); err != nil {
			return nil, empty, err
		}
		if len(w.Sources) >= 100 {
			return nil, empty, errGraphPath
		}
		w.Sources = append(w.Sources, s)
	}
	return w, p, rows.Err()
}

func remoteHistory(ctx context.Context, tx *sql.Tx, vault *secrets.Vault, project, id string) (*GraphHistory, GraphPhysical, error) {
	var empty GraphPhysical
	w := &GraphHistory{Kind: "HISTORICAL", ArtifactID: id, Sources: []GraphHistorySource{}}
	var d GraphPath
	err := tx.QueryRowContext(ctx, `select a.graph_run_id,a.created_at,d.id,d.kind,d.slug,coalesce(d.relative_path,'.'),d.updated_at
 from artifacts a join execution_flow_runs r on r.id=a.graph_run_id and r.project_id=a.project_id
 join project_artifact_definitions d on d.id=a.artifact_definition_id and d.project_id=a.project_id and d.kind='DIRECTORY'
 where a.project_id=$1 and a.id=$2 and r.status='SUCCESS' and r.deleted_at is null`, project, id).Scan(&w.RunID, &w.CreatedAt, &d.ID, &d.Kind, &d.Name, &d.RelativePath, &d.Revision)
	if err != nil {
		return nil, empty, err
	}
	instance, p, hash, err := ResolveGraphPath(ctx, tx, vault, project, d, id)
	if err != nil || instance != id || p.SnapshotRun != w.RunID || p.Collection != "WORK_DIRECTORY" || p.RelativePath != "." || p.SnapshotMode != "FULL" {
		return nil, empty, errGraphPath
	}
	w.ServerID, w.HostKey, w.Size, w.Fingerprint = p.ServerID, p.HostKey, p.Bytes, hash
	reader, pin, err := GraphRelayPin(ctx, tx, p.ServerID, false)
	if err != nil || reader.HostKeyFingerprint != p.HostKey {
		return nil, empty, errGraphPath
	}
	w.SourcePin = pin
	return w, p, nil
}

func (w *GraphHistory) prepare(ctx context.Context, tx *sql.Tx, vault *secrets.Vault, project string, t Target, script *strings.Builder, write bool, automatic bool, relays *[]graphRelay) error {
	if !w.Valid(t) {
		return errGraphPath
	}
	current, p, err := GraphWorkspaceVersion(ctx, tx, vault, project, w.ArtifactID)
	if err != nil {
		return errGraphPath
	}
	// Same-host snapshots accepted before relay support had no reader pin.
	if w.SourcePin == "" && w.ServerID == t.ID {
		current.SourcePin = ""
	}
	if !reflect.DeepEqual(current, w) {
		return errGraphPath
	}
	if w.ManagerArchive {
		if p.archive == nil {
			return errGraphPath
		}
		if write {
			*relays = append(*relays, graphRelay{instance: w.ArtifactID, physical: p, history: true})
		}
	} else if w.ServerID != t.ID {
		relay, err := p.relay(ctx, tx, w.ArtifactID, w.SourcePin, true, automatic)
		if err != nil {
			return err
		}
		if write {
			*relays = append(*relays, relay)
		}
	} else if write {
		fmt.Fprintf(script, "restore_workspace %s %s %s %s:%d\n", w.ArtifactID, p.Token, canvasQuote(p.Path), p.Digest, p.Bytes)
	}
	return nil
}
