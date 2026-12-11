package control

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestImportedEnvelopeHeldByAnotherReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "envelope")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	imported, err := reader.Stat()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- removeImportedEnvelope(t.Context(), path, imported) }()
	select {
	case err := <-done:
		t.Fatalf("cleanup finished with an active reader: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("imported envelope still present: %v", err)
	}
}
