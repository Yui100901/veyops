package taskworker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/google/uuid"
)

func TestGraphManagerHistory(t *testing.T) {
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		vault, err := secrets.New(make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		run, id := uuid.NewString(), uuid.NewString()
		tree := t.TempDir()
		const script = "echo historical"
		if err := os.WriteFile(filepath.Join(tree, "build.sh"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		measured, err := workspace.Directory(ctx, tree, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		var content bytes.Buffer
		gzipper := gzip.NewWriter(&content)
		tw := tar.NewWriter(gzipper)
		// Model a POSIX producer even when the manager's filesystem cannot represent execute bits.
		if err := tw.WriteHeader(&tar.Header{Name: "./build.sh", Mode: 04750, Size: int64(len(script))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, script); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gzipper.Close(); err != nil {
			t.Fatal(err)
		}
		data := t.TempDir()
		key := id + ".tar.gz"
		if err := os.Mkdir(filepath.Join(data, "artifacts"), 0700); err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(data, "artifacts", key)
		if err := os.WriteFile(name, content.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		physical, _ := json.Marshal(map[string]any{
			"kind": "DIRECTORY", "collection": "WORK_DIRECTORY", "location": "BUILDER_PATH", "builderId": "manager", "owner": "MANAGED",
			"workspace": map[string]string{"runId": run, "projectSlug": "demo"}, "ownerToken": vault.ManagerWorkspaceOwner(run, "demo"),
			"path": "/old/root/demo/" + run, "sha256": measured.SHA256, "sizeBytes": measured.SizeBytes,
		})
		statement(t, q, "insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','demo','demo','operator',0,0)")
		statement(t, q, "insert into services(id,project_id,name,slug,runtime_name,created_at,updated_at) values('s','p','demo','demo','demo',0,0)")
		statement(t, q, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g','p',1,'{}',0,0)")
		statement(t, q, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,'{}',0,'operator')")
		statement(t, q, "insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at) values($1,'p','g',1,'f','release','operator','f','h','c','{}','SUCCESS',0)", run)
		statement(t, q, `insert into artifacts(id,project_id,service_id,graph_run_id,artifact_type,artifact_kind,storage_type,storage_key,checksum,size_bytes,physical_json,created_at)
 values($1,'p','s',$2,'FILE','DIRECTORY','LOCAL_FILE',$3,$4,$5,$6,0)`, id, run, `C:\before\artifacts\`+key, fmt.Sprintf("%x", sha256.Sum256(content.Bytes())), content.Len(), string(physical))
		_, plan := seedJob(t, q, 1)
		tx, err := q.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		target := Target{ID: uuid.NewString()}
		source, pin, err := GraphRelayPin(ctx, tx, plan.Targets[0].ID, false)
		if err != nil {
			t.Fatal(err)
		}
		g := GraphCommand{RunID: run, Inputs: []GraphInput{{Source: "FIXED", ServerID: source.ID, SourcePin: pin}}}
		if err = g.checkRelaySources(ctx, tx, target.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.ExecContext(ctx, "update servers set username='rotated' where id=$1", source.ID); err != nil {
			t.Fatal(err)
		}
		if err = g.checkRelaySources(ctx, tx, target.ID); err == nil {
			t.Fatal("accepted revoked graph reader")
		}

		w, p, err := GraphWorkspaceVersion(ctx, tx, vault, "p", id)
		if err != nil || !w.Valid(target) || !w.ManagerArchive || p.archive == nil {
			t.Fatal("invalid manager history", err)
		}
		if _, _, err := GraphWorkspaceVersion(ctx, tx, vault, "other", id); err == nil {
			t.Fatal("cross-project workspace")
		}
		var relays []graphRelay
		if err := w.prepare(ctx, tx, vault, "p", target, &strings.Builder{}, true, false, &relays); err != nil || len(relays) != 1 {
			t.Fatal("materialization", err)
		}
		relay := relays[0]
		try := func(ctx context.Context) error {
			scratch := t.TempDir()
			f, err := os.CreateTemp(scratch, "transfer-")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err = p.archive.copy(ctx, data, f); err != nil {
				return err
			}
			if err = relay.normalize(ctx, f, scratch, ".owner"); err != nil {
				return err
			}
			info, err := os.Stat(filepath.Join(scratch, "restored", "build.sh"))
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0750 {
				t.Fatalf("restored mode = %o, want 0750", info.Mode().Perm())
			}
			gz, err := gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			defer gz.Close()
			tr := tar.NewReader(gz)
			h, err := tr.Next()
			if err != nil || h.Name != "build.sh" || h.Mode != 0750 {
				t.Fatalf("expected executable build.sh without special bits, got %+v (%v)", h, err)
			}
			if data, err := io.ReadAll(tr); err != nil || string(data) != script {
				t.Fatalf("relayed script = %q, err = %v", data, err)
			}
			if _, err := tr.Next(); err != io.EOF {
				t.Fatalf("unexpected extra archive entry: %v", err)
			}
			return nil
		}
		if err := try(ctx); err != nil {
			t.Fatal(err)
		}
		stopped, stop := context.WithCancel(ctx)
		stop()
		if err := try(stopped); err == nil {
			t.Fatal("accepted canceled transfer")
		}
		relay.physical.Digest = strings.Repeat("0", 64)
		if err := try(ctx); err == nil {
			t.Fatal("accepted mismatched tree")
		}
		relay.physical.Digest = measured.SHA256
		content.Bytes()[4] ^= 1 // valid gzip with a changed mtime
		if err := os.WriteFile(name, content.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		if err := try(ctx); err == nil {
			t.Fatal("accepted mismatched archive checksum")
		}
		if _, err = tx.ExecContext(ctx, "update artifacts set pruned_at=1 where id=$1", id); err != nil {
			t.Fatal(err)
		}
		if err = w.prepare(ctx, tx, vault, "p", target, &strings.Builder{}, false, false, nil); err == nil {
			t.Fatal("accepted retired workspace")
		}
	})
}
