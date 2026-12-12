package control

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (f *artifactFixture) cleanupInput(t *testing.T, ids ...string) object {
	t.Helper()
	refs := []object{}
	for _, id := range ids {
		refs = append(refs, object{"artifactId": id, "instanceId": id})
	}
	plan := f.post(t, "artifact-retention/preview", object{"artifacts": refs}, 201)
	return object{"artifacts": refs, "planDigest": plan["planDigest"], "idempotencyKey": uuid.NewString()}
}
func (f *artifactFixture) cleanupArchive(t *testing.T, key string) string {
	t.Helper()
	id := uuid.NewString()
	f.put(t, "insert into artifacts(id,project_id,service_id,artifact_type,storage_type,storage_key,checksum,size_bytes,created_at)values(?,?,?,'FILE','LOCAL_FILE',?,?,7,0)", id, f.project, f.service, key, fmt.Sprintf("%x", sha256.Sum256([]byte("fixture"))))
	return id
}
func (f *artifactFixture) cleanupStatus(t *testing.T, id, want string) {
	t.Helper()
	var status string
	if err := f.q.row("select lifecycle_state from artifacts where id=?", id).Scan(&status); err != nil || status != want {
		t.Fatalf("state %s want %s: %v", status, want, err)
	}
}

func TestArtifactPrune(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newArtifactFixture(t, driver, location)
		r := chi.NewRouter()
		f.q.api.Register(r, map[string]bool{"settings": true}, "test")
		f.router = r
		dir := filepath.Join(f.root, "artifacts")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		key := uuid.NewString() + ".tar.gz"
		file := filepath.Join(dir, key)
		write := func(text string) {
			if err := os.WriteFile(file, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		write("fixture")
		a, b := f.cleanupArchive(t, key), f.cleanupArchive(t, "/old/"+key)
		const route = "artifact-retention/prune"
		stale := f.cleanupInput(t, a)
		f.put(t, "update artifacts set pinned_at=1 where id=?", a)
		f.post(t, route, stale, 409)
		f.cleanupStatus(t, a, "ACTIVE")
		f.put(t, "update artifacts set pinned_at=null where id=?", a)
		args := f.cleanupInput(t, a)
		var wg sync.WaitGroup
		results := make(chan string, 3)
		for range 3 {
			wg.Go(func() { out := f.post(t, route, args, 201); results <- field(out, "id") })
		}
		wg.Wait()
		close(results)
		job := ""
		for id := range results {
			if id == "" || job != "" && job != id {
				t.Fatal("duplicate cleanup", job, id)
			}
			job = id
		}
		if job == "" {
			t.Fatal("no cleanup queued")
		}
		changed := f.cleanupInput(t, b)
		changed["idempotencyKey"] = args["idempotencyKey"]
		f.post(t, route, changed, 409)
		sweep := f.q.api.ArtifactCleanupSweep(nil)
		tick := func() {
			t.Helper()
			if err := sweep(t.Context(), now()); err != nil {
				t.Fatal(err)
			}
		}
		tick()
		f.cleanupStatus(t, a, "DELETED")
		f.cleanupStatus(t, b, "ACTIVE")
		if data, err := os.ReadFile(file); err != nil || string(data) != "fixture" {
			t.Fatal("shared archive removed", err)
		}
		if field(f.post(t, route, args, 201), "id") != job {
			t.Fatal("lost original receipt")
		}
		last := f.post(t, route, f.cleanupInput(t, b), 201)
		// Checksum drift cannot unlink a replacement even when its length matches.
		write("changed")
		tick()
		f.cleanupStatus(t, b, "CLEANING")
		var status string
		if err := f.q.row("select status from artifact_cleanup_items where job_id=?", last["id"]).Scan(&status); err != nil || status != "RETRY" {
			t.Fatal(status, err)
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != "changed" {
			t.Fatal("replacement removed")
		}
		write("fixture")
		f.post(t, "artifact-retention/jobs/"+field(last, "id")+"/retry", object{}, 201)
		claim, err := f.q.claimCleanup(nil)
		if err != nil || claim == nil {
			t.Fatal(claim, err)
		}
		f.put(t, "update artifact_cleanup_items set lease_until=1 where job_id=?", last["id"])
		tick()
		if err = f.q.finishCleanup(*claim, cleanupDecision{}, cleanupDone(), nil, nil); !errors.Is(err, errCleanupClaim) {
			t.Fatal("late receipt", err)
		}
		f.cleanupStatus(t, b, "DELETED")
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("archive still present", err)
		}
		// Losing the administrator role after enqueue must not delete anything.
		write("fixture")
		revoke := f.cleanupArchive(t, key)
		f.post(t, route, f.cleanupInput(t, revoke), 201)
		f.put(t, "update users set role='OPERATOR' where id='u'")
		tick()
		f.cleanupStatus(t, revoke, "ACTIVE")
		if _, err := os.Stat(file); err != nil {
			t.Fatal("revoked admin removed file")
		}
		f.post(t, route, object{}, 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		testPruneManagerSlot(t, f, tick)
		testPruneRetired(t, f)
	})
}

func testPruneManagerSlot(t *testing.T, f *artifactFixture, tick func()) {
	t.Helper()
	slot, artifact := uuid.NewString(), uuid.NewString()
	base, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "artifact-objects", slot)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	value := "fixture"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
	owner := f.q.api.Vault.ArtifactOwner("manager", slot)
	for k, v := range map[string]string{".owner": owner, ".digest": digest + ":7", "payload": value} {
		if err = os.WriteFile(filepath.Join(dir, k), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p := object{"kind": "FILE", "location": "BUILDER_PATH", "builderId": "manager", "path": filepath.Join(dir, "payload"), "sha256": digest, "sizeBytes": 7, "owner": "MANAGED", "ownerToken": owner}
	f.put(t, `insert into artifacts(id,project_id,service_id,artifact_type,artifact_kind,storage_type,storage_key,physical_key,physical_json,created_at)
 values(?,?,?,'FILE','FILE','LOCAL_FILE','file',?,?,0)`, artifact, f.project, f.service, artifactLocationKey(p), encode(p))
	in := f.cleanupInput(t, artifact)
	f.post(t, "artifact-retention/prune", in, 201)
	f.put(t, "update artifacts set pinned_at=1 where id=?", artifact)
	tick()
	f.cleanupStatus(t, artifact, "ACTIVE")
	if _, err = os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	f.put(t, "update artifacts set pinned_at=null where id=?", artifact)
	f.post(t, "artifact-retention/prune", f.cleanupInput(t, artifact), 201)
	tick()
	f.cleanupStatus(t, artifact, "DELETED")
	if _, err = os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unshared verified slot remains", err)
	}
}
func testPruneRetired(t *testing.T, f *artifactFixture) {
	t.Helper()
	key := uuid.NewString() + ".tar.gz"
	path := filepath.Join(f.root, "artifacts", key)
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	a, b := f.cleanupArchive(t, key), f.cleanupArchive(t, key)
	id := uuid.NewString()
	f.put(t, "insert into environments(id,project_id,name,slug,environment_type,created_at,updated_at) values(?,?,'dev','dev','CUSTOM',0,0)", id, f.project)
	f.put(t, "insert into pipelines(id,project_id,service_id,name,created_at,updated_at)values(?,?,?,'pipeline',0,0)", id, f.project, f.service)
	f.put(t, "insert into pipeline_versions(id,pipeline_id,version,definition_json,created_by,created_at) values(?,?,1,'{}','u',0)", id, id)
	f.put(t, "insert into tasks(id,task_type,status,created_by,payload_json,created_at,updated_at) values(?,'PIPELINE','SUCCESS','u','{}',0,0)", id)
	f.put(t, "insert into pipeline_runs(id,task_id,pipeline_id,pipeline_version_id,project_id,service_id,environment_id,git_ref,commit_sha,build_location_snapshot,artifact_type_snapshot,created_at)values(?,?,?,?,?,?,?,'main','abc','MANAGER','FILE',0)", id, id, id, id, f.project, f.service, id)
	f.put(t, "update artifacts set pipeline_run_id=? where id in (?,?)", id, a, b)
	f.put(t, "update artifacts set pinned_at=1 where id=?", b)
	input := object{"artifactIds": []string{a}, "confirmed": true}
	out := f.post(t, "artifact-retention/prune", input, 201)
	if len(items(out["skipped"])) != 1 {
		t.Fatal(out)
	}
	f.put(t, "update artifacts set pinned_at=null where id=?", b)
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	f.post(t, "artifact-retention/prune", input, 409)
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	out = f.post(t, "artifact-retention/prune", input, 201)
	if len(items(out["pruned"])) != 2 {
		t.Fatal(out)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("archive still present", err)
	}
}
