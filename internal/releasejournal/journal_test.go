package releasejournal

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Yui100901/veyops/internal/store"
)

func TestActivationReplayPreservesFirstEvidence(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, "sqlite", filepath.Join(t.TempDir(), "journal.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE task_targets(id TEXT, task_id TEXT);
CREATE TABLE deployment_records(id TEXT PRIMARY KEY, status TEXT, task_target_id TEXT, activated_at INTEGER, compose_release_json TEXT);
INSERT INTO deployment_records(id,status) VALUES ('release','RUNNING')`)
	if err != nil {
		t.Fatal(err)
	}
	first := json.RawMessage(`{"project":"initial"}`)
	ack := Request{Op: "activate", ID: "release", Compose: first}
	activate := func() {
		t.Helper()
		result, err := Apply(ctx, db, ack)
		if err != nil || !result.Applied {
			t.Fatalf("activation: %+v, %v", result, err)
		}
	}
	activate()
	var activated int64
	var evidence string
	read := func() {
		t.Helper()
		if err := db.QueryRow("select activated_at,compose_release_json from deployment_records where id='release'").Scan(&activated, &evidence); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if activated <= 0 || evidence != string(first) {
		t.Fatalf("first acknowledgement: %d %s", activated, evidence)
	}
	// Give the first receipt a distinct timestamp without relying on wall-clock sleeps.
	if _, err := db.Exec("update deployment_records set activated_at=123 where id='release'"); err != nil {
		t.Fatal(err)
	}
	ack.Compose = json.RawMessage(`{"project":"later"}`)
	activate()
	read()
	if activated != 123 || evidence != string(first) {
		t.Fatalf("replayed acknowledgement changed original: %d %s", activated, evidence)
	}
}
