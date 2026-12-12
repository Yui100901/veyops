package taskworker

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/workspace"
	"github.com/google/uuid"
)

// A legacy workspace may no longer have a named definition. Exercise the
// original shared lock, inode identity and literal exclusions on a real tree.
func TestGraphRetainedWorkspace(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires GNU tar, find, realpath and flock")
	}
	databases(t, func(t *testing.T, q, _ *Queue) {
		ctx := t.Context()
		vault, err := secrets.New(make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		_, plan := seedJob(t, q, 1)
		src := plan.Targets[0]
		run, id := uuid.NewString(), uuid.NewString()
		home := t.TempDir()
		dir := filepath.Join(home, "old root", "demo", run)
		ctl := filepath.Join(filepath.Dir(dir), ".runs", run)
		for _, name := range []string{dir, ctl} {
			if err := os.MkdirAll(name, 0700); err != nil {
				t.Fatal(err)
			}
		}
		write := func(name, content string) {
			t.Helper()
			if err := os.WriteFile(name, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(dir, ".env"), "private")
		write(filepath.Join(dir, "omit[1]"), "skip")
		write(filepath.Join(dir, "omit1"), "kept")
		write(filepath.Join(ctl, "lock"), "")
		token := vault.RemoteWorkspaceOwner(run, "demo", src.ID, "~/old root")
		write(filepath.Join(ctl, "owner"), token)
		inode, err := exec.CommandContext(ctx, "stat", "-c", "%d:%i", dir).Output()
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(ctl, "identity"), string(inode))
		exclude := []string{"omit[1]"}
		d, err := workspace.Directory(ctx, dir, true, exclude)
		if err != nil {
			t.Fatal(err)
		}
		p := GraphPhysical{Kind: "DIRECTORY", Location: "SERVER_PATH", Collection: "WORK_DIRECTORY", Path: dir, ServerID: src.ID, HostKey: src.HostKeyFingerprint, Owner: "MANAGED", Token: token, Digest: d.SHA256, Bytes: d.SizeBytes,
			Workspace: &retainedWorkspace{RunID: run, ProjectSlug: "demo", TargetRoot: "~/old root", ExcludePaths: exclude}}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		statement(t, q, "insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','demo','demo','operator',0,0)")
		statement(t, q, "insert into services(id,project_id,name,slug,runtime_name,created_at,updated_at) values('s','p','demo','demo','demo',0,0)")
		statement(t, q, "insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('g','p',1,'{}',0,0)")
		statement(t, q, "insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_at,created_by) values('v','g',1,1,'{}',0,'operator')")
		statement(t, q, "insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at,execution_server_id) values($1,'p','g',1,'f','release','operator','f','h','c','{}','SUCCESS',0,$2)", run, src.ID)
		statement(t, q, `insert into artifacts(id,project_id,service_id,graph_run_id,artifact_type,artifact_kind,storage_type,storage_key,checksum,size_bytes,physical_json,created_at,server_id)
 values($1,'p','s',$2,'FILE','DIRECTORY','REMOTE_FILE',$3,$4,$5,$6,0,$7)`, id, run, dir, d.SHA256, d.SizeBytes, string(raw), src.ID)
		tx, err := q.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		history, _, err := GraphWorkspaceVersion(ctx, tx, vault, "p", id)
		if err != nil || !history.Valid(src) {
			t.Fatal("retained workspace unavailable", err)
		}
		var relays []graphRelay
		if err = history.prepare(ctx, tx, vault, "p", src, &strings.Builder{}, true, false, &relays); err != nil || len(relays) != 1 {
			t.Fatal("preparation failed", err)
		}
		export := func() ([]byte, error) {
			c := exec.CommandContext(ctx, "bash", "-s")
			c.Env = append(os.Environ(), "HOME="+home)
			c.Stdin = strings.NewReader("set -euo pipefail\nunset CDPATH\n" + workspace.RemoteDigest() + p.Workspace.export(p))
			return c.Output()
		}
		wire, err := export()
		if err != nil {
			t.Fatal("export", err)
		}
		restored := filepath.Join(home, "copy")
		if err := workspace.Restore(ctx, bytes.NewReader(wire), restored, workspace.Digest{}, d, false); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{".env", "omit[1]"} {
			if _, err := os.Stat(filepath.Join(restored, name)); !os.IsNotExist(err) {
				t.Fatal("included reserved file", name)
			}
		}
		write(filepath.Join(ctl, "identity"), "1:2")
		if wire, err := export(); err == nil || len(wire) != 0 {
			t.Fatal("accepted replaced inode")
		}
		p.Workspace.ExcludePaths = []string{"../outside"}
		if p.Workspace.valid(vault, p, run) {
			t.Fatal("accepted escaping exclusion")
		}
	})
}
