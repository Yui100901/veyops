package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type Vault struct {
	aead cipher.AEAD
	key  [32]byte
}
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
	return &Vault{a, [32]byte(key)}, e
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
	var o map[string]string
	if err := v.Decode(en, &o); err != nil || o == nil {
		return nil, errors.New("invalid encrypted credential")
	}
	return o, nil
}

// Decode opens a TS-compatible AES-GCM envelope into its protocol-specific JSON payload.
func (v *Vault) Decode(en Envelope, dst any) error {
	bad := errors.New("invalid encrypted credential")
	dec := base64.StdEncoding.DecodeString
	n, e := dec(en.Nonce)
	if e != nil || len(n) != v.aead.NonceSize() {
		return bad
	}
	tag, e := dec(en.Tag)
	if e != nil || len(tag) != v.aead.Overhead() {
		return bad
	}
	ct, e := dec(en.Ciphertext)
	if e != nil {
		return bad
	}
	plain, e := v.aead.Open(nil, n, append(ct, tag...), nil)
	if e != nil {
		return bad
	}
	if json.Unmarshal(plain, dst) != nil {
		return bad
	}
	return nil
}

// OpenConfigSource accepts the TypeScript preview envelope and binds its AES-GCM
// authentication data to the preview ID. The decoded file never enters a log.
func (v *Vault) OpenConfigSource(id, encoded string) (string, error) {
	return v.OpenBound("config-file:"+id, encoded, 256<<10)
}

// OpenBound checks the protocol-specific associated data before releasing plaintext.
func (v *Vault) OpenBound(aad, encoded string, limit int) (string, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(limit+28) {
		return "", errors.New("invalid config source")
	}
	raw, e := base64.StdEncoding.DecodeString(encoded)
	if e != nil || len(raw) < 28 {
		return "", errors.New("invalid config source")
	}
	ct := make([]byte, 0, len(raw)-12)
	ct = append(ct, raw[28:]...)
	ct = append(ct, raw[12:28]...)
	data, e := v.aead.Open(nil, raw[:12], ct, []byte(aad))
	if e != nil {
		return "", errors.New("invalid config source")
	}
	return string(data), nil
}

// SealBound encodes nonce, authentication tag and ciphertext in Node's layout.
func (v *Vault) SealBound(aad, text string) (string, error) {
	nonce := make([]byte, v.aead.NonceSize())
	if _, e := rand.Read(nonce); e != nil {
		return "", e
	}
	encrypted := v.aead.Seal(nil, nonce, []byte(text), []byte(aad))
	n := len(encrypted) - v.aead.Overhead()
	frame := append(nonce, encrypted[n:]...)
	frame = append(frame, encrypted[:n]...)
	return base64.StdEncoding.EncodeToString(frame), nil
}

// VariableRevision matches the shared revision protocol used by the project editor.
func (v *Vault) VariableRevision(entries string) string {
	mac := hmac.New(sha256.New, v.key[:])
	mac.Write([]byte("variable-scope\x00"))
	mac.Write([]byte(entries))
	return hex.EncodeToString(mac.Sum(nil))
}

// ScheduleSlot authenticates only this pinned occurrence to the shared graph executor.
func (v *Vault) ScheduleSlot(slot string) string {
	mac := hmac.New(sha256.New, v.key[:])
	mac.Write([]byte("veyops/canvas-slot/v1/" + slot))
	return hex.EncodeToString(mac.Sum(nil))
}

// ArtifactOwner authenticates a managed slot without disclosing the installation key.
func (v *Vault) ArtifactOwner(scope, instance string) string {
	data, _ := json.Marshal([]string{"managed-artifact-v1", scope, instance})
	mac := hmac.New(sha256.New, v.key[:])
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// ManagerWorkspaceOwner authenticates legacy manager workspace archives.
func (v *Vault) ManagerWorkspaceOwner(run, slug string) string {
	payload, _ := json.Marshal([]any{"project-execution-workspace", run, slug, nil})
	mac := hmac.New(sha256.New, v.key[:])
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

func (v *Vault) RemoteWorkspaceOwner(run, slug, server, root string) string {
	// The path is signed verbatim, including '&' in directory names.
	var payload strings.Builder
	enc := json.NewEncoder(&payload)
	enc.SetEscapeHTML(false)
	_ = enc.Encode([]any{"project-execution-workspace", run, slug, []string{server, root}})
	mac := hmac.New(sha256.New, v.key[:])
	mac.Write([]byte(strings.TrimSuffix(payload.String(), "\n")))
	return hex.EncodeToString(mac.Sum(nil))
}

// NotificationCode binds verification to the account and the address at issuance.
func (v *Vault) NotificationCode(user, email, code string) string {
	data, _ := json.Marshal([]string{"notification-email-v1", user, email, code})
	mac := hmac.New(sha256.New, v.key[:])
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}
