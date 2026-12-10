package control

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func testInitialProvider(t *testing.T, a, b *API, q *request) {
	t.Helper()
	key := make([]byte, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	plain := encode(object{"name": "installer", "baseUrl": "https://provider.invalid/v1/", "model": "sample", "apiKey": "fixture-installer-secret", "timeoutSeconds": 45, "enabled": true})
	box := gcm.Seal(nil, nonce, []byte(plain), nil)
	split := len(box) - gcm.Overhead()
	env := object{"version": 1, "nonce": base64.StdEncoding.EncodeToString(nonce), "authTag": base64.StdEncoding.EncodeToString(box[split:]), "ciphertext": base64.StdEncoding.EncodeToString(box[:split])}
	dir := t.TempDir()
	file := filepath.Join(dir, "config", "ai-bootstrap.json")
	if err = os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = a.ImportInitialProvider(t.Context(), dir); err == nil {
		t.Fatal("invalid envelope accepted")
	}
	if _, err = os.Stat(file); err != nil {
		t.Fatal("invalid setup file lost", err)
	}
	if err = os.WriteFile(file, []byte(encode(env)), 0600); err != nil {
		t.Fatal(err)
	}
	b.Vault = a.Vault
	done := make(chan error, 2)
	for _, api := range []*API{a, b} {
		go func() { done <- api.ImportInitialProvider(t.Context(), dir) }()
	}
	for range 2 {
		if err = <-done; err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("successful envelope was not consumed", err)
	}
	var count int
	if err = q.row("select count(*) from ai_providers p join credentials c on c.id=p.credential_id where p.name='installer' and p.timeout_seconds=45 and p.enabled=1 and c.type='API_KEY'").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
