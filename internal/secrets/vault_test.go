package secrets

import (
	"bytes"
	"testing"
)

func TestNodeAESGCMEnvelope(t *testing.T) {
	// crypto.createCipheriv('aes-256-gcm', Buffer.alloc(32,0x32), Buffer.alloc(12,0x21))
	v, e := New(bytes.Repeat([]byte{0x32}, 32))
	if e != nil {
		t.Fatal(e)
	}
	en := Envelope{"CMu8RTWC03DgAzbjs8YTfyxFvKzGrycPF09Ou5Q=", "ISEhISEhISEhISEh", "sRnqLIa7LNkZdFI/JPt94w=="}
	raw, e := v.Open(en)
	if e != nil || raw["password"] != "fixture-中文" {
		t.Fatal("historical envelope incompatible", e)
	}
	en.Tag = "AAAAAAAAAAAAAAAAAAAAAA=="
	if _, e = v.Open(en); e == nil {
		t.Fatal("accepted changed auth tag")
	}
}
