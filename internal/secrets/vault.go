package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type Vault struct{ aead cipher.AEAD }
type Envelope struct{ Ciphertext, Nonce, Tag string }

func New(key []byte) (*Vault, error) {
	if len(key) != 32 {
		return nil, errors.New("expected 32-byte encryption key")
	}
	b, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	a, e := cipher.NewGCM(b)
	return &Vault{a}, e
}
func Key() ([]byte, error) {
	s := os.Getenv("ENCRYPTION_KEY")
	if s == "" && os.Getenv("NODE_ENV") != "production" {
		dir := os.Getenv("DATA_DIR")
		if dir == "" {
			dir = "data"
		}
		b, e := os.ReadFile(filepath.Join(dir, "config", "encryption.key"))
		if e != nil {
			return nil, errors.New("configure ENCRYPTION_KEY or supply the installation key")
		}
		s = strings.TrimSpace(string(b))
	}
	k, e := hex.DecodeString(s)
	if e != nil || len(k) != 32 {
		return nil, errors.New("ENCRYPTION_KEY must be 64 hex characters")
	}
	return k, nil
}
func (v *Vault) Seal(o map[string]string) (Envelope, error) {
	plain, e := json.Marshal(o)
	if e != nil {
		return Envelope{}, e
	}
	nonce := make([]byte, v.aead.NonceSize())
	rand.Read(nonce)
	ct := v.aead.Seal(nil, nonce, plain, nil)
	n := len(ct) - v.aead.Overhead()
	enc := base64.StdEncoding.EncodeToString
	return Envelope{enc(ct[:n]), enc(nonce), enc(ct[n:])}, nil
}
func (v *Vault) Open(en Envelope) (map[string]string, error) {
	bad := errors.New("invalid encrypted credential")
	dec := base64.StdEncoding.DecodeString
	n, e := dec(en.Nonce)
	if e != nil || len(n) != v.aead.NonceSize() {
		return nil, bad
	}
	tag, e := dec(en.Tag)
	if e != nil || len(tag) != v.aead.Overhead() {
		return nil, bad
	}
	ct, e := dec(en.Ciphertext)
	if e != nil {
		return nil, bad
	}
	plain, e := v.aead.Open(nil, n, append(ct, tag...), nil)
	if e != nil {
		return nil, bad
	}
	var o map[string]string
	if json.Unmarshal(plain, &o) != nil || o == nil {
		return nil, bad
	}
	return o, nil
}
