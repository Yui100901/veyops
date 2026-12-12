package taskworker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

// GraphPath freezes a named entry from the project catalog. No user supplied
// absolute path or server-side capability may enter the task payload.
type GraphPath struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	RelativePath string `json:"relativePath"`
	Revision     int64  `json:"revision"`
}

type GraphInput struct {
	Pull           *GraphRegistry `json:"pull,omitempty"`
	SourcePin      string         `json:"sourcePin,omitempty"`
	ImageReference string         `json:"imageReference,omitempty"`
	BuildNodeID    string         `json:"buildNodeId,omitempty"`
	SourceRunID    string         `json:"sourceRunId,omitempty"`
	SourceFlow     string         `json:"sourceFlowId,omitempty"`
	DefinitionID   string         `json:"artifactDefinitionId"`
	Key            string         `json:"key"`
	Name           string         `json:"name"`
	Kind           string         `json:"kind"`
	Source         string         `json:"source"`
	Parameter      string         `json:"parameterId"`
	Variable       string         `json:"environmentVariable"`
	Alias          string         `json:"legacyEnvironmentVariable,omitempty"`
	RelativePath   string         `json:"relativePath"`
	Slug           string         `json:"slug"`
	Revision       int64          `json:"revision"`
	ArtifactID     string         `json:"artifactId,omitempty"`
	Fingerprint    string         `json:"fingerprint,omitempty"`
	ServerID       string         `json:"sourceServerId,omitempty"`
	HostKey        string         `json:"sourceHostKeyFingerprint,omitempty"`
}

func (i GraphInput) Definition() GraphPath {
	return GraphPath{i.DefinitionID, i.Slug, i.Kind, i.RelativePath, i.Revision}
}

// The persisted v1 physical identity is hashed here, never copied into the
// preview or command. Re-read it before every consuming job.
type GraphPhysical struct {
	Published      *graphPublishedImage `json:"publishedImage,omitempty"`
	Workspace      *retainedWorkspace   `json:"workspace,omitempty"`
	ImageReference string               `json:"imageReference,omitempty"`
	ImageID        string               `json:"imageId,omitempty"`
	EngineID       string               `json:"engineId,omitempty"`
	Platform       string               `json:"platform,omitempty"`
	Kind           string               `json:"kind"`
	Location       string               `json:"location"`
	Owner          string               `json:"owner"`
	Path           string               `json:"path"`
	Token          string               `json:"ownerToken"`
	ServerID       string               `json:"serverId"`
	HostKey        string               `json:"hostKeyFingerprint"`
	RelativePath   string               `json:"sourceRelativePath"`
	Digest         string               `json:"sha256"`
	Bytes          int64                `json:"sizeBytes"`
	Collection     string               `json:"collection,omitempty"`
	SnapshotRun    string               `json:"snapshotRunId,omitempty"`
	SnapshotMode   string               `json:"snapshotMode,omitempty"`
	FileName       string               `json:"fileName,omitempty"`
	archive        *graphArchive
}

var graphChecksum = regexp.MustCompile(`^[0-9a-f]{64}$`)
var graphPathVariable = regexp.MustCompile(`^VEYOPS_ARTIFACT_[A-Z0-9_]{1,255}$`)
var errGraphPath = errors.New("产物定义、实物归属或完整性已变化")

func validPathID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == s
}

func (d GraphPath) Valid() bool {
	name := d.RelativePath
	if !validPathID(d.ID) || d.Name == "" || d.Kind != "DIRECTORY" && d.Kind != "FILE" || d.Kind == "FILE" && name == "." ||
		name == "" || len(name) > 4096 || path.IsAbs(name) || path.Clean(name) != name || strings.Contains(name, "\\") || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || part == ".git" || part == ".env" || strings.HasPrefix(part, ".env.") || part == ".veyops" || strings.HasPrefix(part, ".veyops-owner-") {
			return false
		}
	}
	return true
}

func (d GraphPath) current(ctx context.Context, tx *sql.Tx, project string) error {
	if !d.ValidInput() {
		return errGraphPath
	}
	var valid bool
	if err := tx.QueryRowContext(ctx, `select exists(select 1 from project_artifact_definitions where project_id=$1 and id=$2 and slug=$3 and kind=$4 and coalesce(relative_path,'.')=$5 and updated_at=$6)`,
		project, d.ID, d.Name, d.Kind, d.RelativePath, d.Revision).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return errGraphPath
	}
	return nil
}

func (i GraphInput) Valid(t Target) bool {
	if i.Pull != nil && (i.Kind != "DOCKER_IMAGE" || i.Source == "CURRENT" || !i.Pull.Valid()) {
		return false
	}
	if !i.Definition().ValidInput() || !graphPathVariable.MatchString(i.Variable) || i.Alias != "" && !graphPathVariable.MatchString(i.Alias) {
		return false
	}
	if i.Kind == "DOCKER_IMAGE" {
		if i.Source != "CURRENT" && (!graphChecksum.MatchString(i.SourcePin) || !GraphImageSocket(t.DockerSocketPath) || !graphImageReference.MatchString(i.ImageReference) || i.BuildNodeID != "") {
			return false
		}
	} else if i.BuildNodeID != "" || i.ImageReference != "" {
		return false
	}
	if i.Source == "CURRENT" {
		return i.ImageReference == "" && i.ArtifactID == "" && i.Fingerprint == ""
	}
	return (i.Source == "FIXED" || i.Source == "RUN_PARAMETER" || i.Source == "UPSTREAM" && validPathID(i.SourceRunID) && i.SourceFlow != "") && validPathID(i.ArtifactID) && graphChecksum.MatchString(i.Fingerprint) && validGraphSource(t, i.ServerID, i.HostKey, i.SourcePin)
}

// ResolveGraphPath accepts only a single active instance or an unambiguous
// logical version from this project. An unmanaged file or a different server
// is never substituted for an approved input.
func ResolveGraphPath(ctx context.Context, tx *sql.Tx, vault *secrets.Vault, project string, d GraphPath, id string) (string, GraphPhysical, string, error) {
	var p GraphPhysical
	if tx == nil || vault == nil || !validPathID(id) || !d.Valid() {
		return "", p, "", errGraphPath
	}
	rows, err := tx.QueryContext(ctx, `select id,server_id,storage_key,physical_json,checksum,size_bytes,coalesce(graph_run_id,'')
    from artifacts where project_id=$1 and artifact_definition_id=$2 and artifact_kind=$3 and (id=$4 or logical_artifact_id=$4)
	and lifecycle_state='ACTIVE' and pruned_at is null and temporary_root_id is null and archive_deleted_at is null
	and storage_type='REMOTE_FILE' and artifact_type='FILE' and physical_json is not null order by id limit 2`, project, d.ID, d.Kind, id)
	if err != nil {
		return "", p, "", err
	}
	defer rows.Close()
	var row graphPathRecord
	if !rows.Next() {
		return "", p, "", errGraphPath
	}
	if err := rows.Scan(&row.instance, &row.server, &row.key, &row.raw, &row.digest, &row.n, &row.run); err != nil {
		return "", p, "", err
	}
	if rows.Next() || rows.Err() != nil {
		return "", p, "", errGraphPath
	}
	p, hash, err := row.verify(vault, d.Kind)
	if err == nil && p.Workspace != nil {
		var valid bool
		err = tx.QueryRowContext(ctx, `select exists(select 1 from execution_flow_runs where id=$1 and project_id=$2 and status='SUCCESS' and deleted_at is null
        and (execution_server_id is null or execution_server_id=$3))`, row.run, project, row.server).Scan(&valid)
		if err == nil && !valid {
			err = errGraphPath
		}
	}
	return row.instance, p, hash, err
}

type graphPathRecord struct {
	instance, server, key, raw, digest, run string
	n                                       int64
}

func (r graphPathRecord) verify(vault *secrets.Vault, kind string) (GraphPhysical, string, error) {
	var p GraphPhysical
	if !validPathID(r.instance) || json.Unmarshal([]byte(r.raw), &p) != nil ||
		p.Owner != "MANAGED" || p.Location != "SERVER_PATH" || p.Kind != kind || p.ServerID != r.server || p.HostKey == "" ||
		p.Path != r.key || !path.IsAbs(r.key) || path.Clean(r.key) != r.key || strings.ContainsFunc(r.key, unicode.IsControl) ||
		p.Digest != r.digest || !graphChecksum.MatchString(r.digest) || r.n != p.Bytes || r.n < 0 || r.n > 1<<53-1 ||
		(p.Kind == "FILE" && (p.FileName == "" || path.Base(p.FileName) != p.FileName || p.FileName == ".." || p.FileName == "." || strings.ContainsFunc(p.FileName, unicode.IsControl))) {
		return p, "", errGraphPath
	}
	if p.Workspace != nil {
		if !p.Workspace.valid(vault, p, r.run) {
			return p, "", errGraphPath
		}
	} else if !strings.HasSuffix(r.key, "/.veyops/artifacts/"+r.instance+"/payload") || !hmac.Equal([]byte(p.Token), []byte(vault.ArtifactOwner(r.server, r.instance))) {
		return p, "", errGraphPath
	}
	hash := sha256.Sum256([]byte(r.raw))
	return p, hex.EncodeToString(hash[:]), nil
}

func (i GraphInput) exports(run string) string {
	dir := i.RelativePath
	if i.Source != "CURRENT" {
		dir = path.Join(".veyops", "inputs", i.ArtifactID, "payload")
	}
	// Place the value relative to the canonical workspace, never the shell's
	// current directory. A user-provided file name is quoted as one literal.
	entry := `"$VEYOPS_WORKSPACE"`
	if dir != "." {
		entry += canvasQuote("/" + dir)
	}
	if i.Kind == "DOCKER_IMAGE" {
		entry = canvasQuote(i.imageRef(run))
	}
	out := fmt.Sprintf("export %s=%s || exit 125\n", i.Variable, entry)
	if i.Alias != "" {
		out += fmt.Sprintf("export %s=%s || exit 125\n", i.Alias, entry)
	}
	return out
}

func graphPathIdentity(project, run, definition, server string) (string, string) {
	return graphArtifactIdentity(project, run, "path:"+definition, server)
}

func graphArtifactIdentity(project, run, key, server string) (string, string) {
	stable := func(parts []any) string {
		raw, _ := json.Marshal(parts)
		d := sha256.Sum256(raw)
		d[6] = d[6]&0x0f | 0x80
		d[8] = d[8]&0x0f | 0xa0
		return uuid.UUID(d[:16]).String()
	}
	logical := stable([]any{"artifact", project, run, []string{"flow-image", key}})
	return logical, stable([]any{"instance", logical, server})
}

// The signed-in caller cannot name an arbitrary prior run. The persisted event
// and its owner must still point to the exact approved producer and instance.
func (i GraphInput) checkUpstream(ctx context.Context, tx *sql.Tx, run string) error {
	var valid bool
	err := tx.QueryRowContext(ctx, `select exists(select 1 from execution_flow_runs r
 join execution_graph_trigger_event_runs l on l.run_id=r.id
 join execution_graph_trigger_events e on e.id=l.event_id and e.status='QUEUED'
 join execution_flow_runs u on u.id=e.event_key and u.project_id=r.project_id and u.status='SUCCESS' and u.deleted_at is null
 join artifacts a on a.graph_run_id=u.id and a.project_id=r.project_id and a.server_id=$6
 where r.id=$1 and r.trigger_type='UPSTREAM' and u.id=$2 and u.flow_id=$3 and a.id=$4 and a.artifact_definition_id=$5
 and a.lifecycle_state='ACTIVE' and a.pruned_at is null and a.temporary_root_id is null and a.archive_deleted_at is null)`,
		run, i.SourceRunID, i.SourceFlow, i.ArtifactID, i.DefinitionID, i.ServerID).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return errGraphPath
	}
	return nil
}

func validGraphSource(target Target, server, hostKey, pin string) bool {
	if server == target.ID {
		return hostKey != "" && hostKey == target.HostKeyFingerprint
	}
	return validPathID(server) && hostKey != "" && graphChecksum.MatchString(pin)
}
