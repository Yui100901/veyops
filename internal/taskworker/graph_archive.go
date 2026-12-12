package taskworker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Yui100901/veyops/internal/archivefile"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/workspace"
)

type graphArchive struct {
	name   string
	digest workspace.Digest
}

// Older versions kept a gzip archive under DATA_DIR/artifacts. They stored
// the archive digest in the row and an independent tree digest in physical_json.
// The original manager workspace need not still exist after a backup restore.
func managerHistory(ctx context.Context, tx *sql.Tx, vault *secrets.Vault, project, id string) (*GraphHistory, GraphPhysical, error) {
	var p GraphPhysical
	var raw, key string
	var a graphArchive
	w := &GraphHistory{Kind: "HISTORICAL", ArtifactID: id, ManagerArchive: true, Sources: []GraphHistorySource{}}
	err := tx.QueryRowContext(ctx, `select a.graph_run_id,a.created_at,a.storage_key,a.checksum,a.size_bytes,a.physical_json
 from artifacts a join execution_flow_runs r on r.id=a.graph_run_id and r.project_id=a.project_id
 where a.project_id=$1 and a.id=$2 and a.storage_type='LOCAL_FILE' and a.artifact_type='FILE' and a.artifact_kind='DIRECTORY'
 and a.server_id is null and a.lifecycle_state='ACTIVE' and a.pruned_at is null and a.archive_deleted_at is null
 and a.temporary_root_id is null and r.status='SUCCESS' and r.deleted_at is null`, project, id).Scan(&w.RunID, &w.CreatedAt, &key, &a.digest.SHA256, &a.digest.SizeBytes, &raw)
	if err != nil {
		return nil, p, err
	}
	var legacy struct {
		BuilderID string
		Workspace struct{ RunID, ProjectSlug, TargetRoot string }
	}
	a.name = key[strings.LastIndexAny(key, "/\\")+1:]
	stem, ok := strings.CutSuffix(a.name, ".tar.gz")
	if !ok || !(validPathID(stem) || len(stem) == 73 && stem[36] == '-' && validPathID(stem[:36]) && validPathID(stem[37:])) ||
		a.digest.SizeBytes <= 0 || a.digest.SizeBytes > workspace.MaxRestore || !graphChecksum.MatchString(a.digest.SHA256) ||
		json.Unmarshal([]byte(raw), &legacy) != nil || json.Unmarshal([]byte(raw), &p) != nil ||
		!validPathID(w.RunID) || legacy.Workspace.RunID != w.RunID || !canvasSlug.MatchString(legacy.Workspace.ProjectSlug) ||
		legacy.Workspace.TargetRoot != "" || legacy.BuilderID != "manager" || p.ServerID != "" || p.HostKey != "" ||
		p.Owner != "MANAGED" || p.Kind != "DIRECTORY" || p.Location != "BUILDER_PATH" || p.Collection != "WORK_DIRECTORY" || p.SnapshotMode != "" || p.SnapshotRun != "" ||
		!graphChecksum.MatchString(p.Digest) || p.Bytes < 0 || p.Bytes > workspace.MaxRestore ||
		!hmac.Equal([]byte(p.Token), []byte(vault.ManagerWorkspaceOwner(w.RunID, legacy.Workspace.ProjectSlug))) {
		return nil, p, errGraphPath
	}
	bound, _ := json.Marshal([]any{a.name, a.digest, raw})
	w.Fingerprint = fmt.Sprintf("%x", sha256.Sum256(bound))
	w.Size = a.digest.SizeBytes
	p.archive = &a
	return w, p, nil
}

type graphWriter struct {
	ctx context.Context
	out io.Writer
}

func (w graphWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.out.Write(b)
}

func (a graphArchive) copy(ctx context.Context, dataDir string, wire *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := archivefile.Directory(dataDir, "artifacts")
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := archivefile.Open(root, a.name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() != a.digest.SizeBytes {
		return errGraphPath
	}
	if _, err = io.CopyN(graphWriter{ctx, wire}, f, info.Size()); err != nil {
		return err
	}
	current, err := root.Lstat(a.name)
	if err != nil || !os.SameFile(info, current) || !current.ModTime().Equal(info.ModTime()) || current.Size() != info.Size() {
		return errGraphPath
	}
	return ctx.Err()
}
