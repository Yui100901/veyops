package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

var invalidBootstrap = errors.New("invalid AI bootstrap envelope")

func providerURL(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || !validText(base, 1, 2048) || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(base, "#") {
		return "", invalidBootstrap
	}
	endpoint := strings.TrimRight(base, "/")
	if u.Scheme == "https" {
		return endpoint, nil
	}
	if u.Scheme == "http" {
		host := strings.ToLower(u.Hostname())
		if host == "localhost" || host == "127.0.0.1" || host == "::1" {
			return endpoint, nil
		}
		ip, err := netip.ParseAddr(host)
		if err == nil && ip.Is4() && ip.IsPrivate() {
			for _, allowed := range strings.Split(os.Getenv("VEYOPS_AI_HTTP_ENDPOINTS"), ",") {
				if strings.TrimRight(strings.TrimSpace(allowed), "/") == endpoint {
					return endpoint, nil
				}
			}
		}
	}
	return "", invalidBootstrap
}

// ImportInitialProvider consumes the installer's encrypted file after the provider,
// its credential and their audit records have committed to the same database.
func (a *API) ImportInitialProvider(ctx context.Context, dir string) error {
	path := filepath.Join(dir, "config", "ai-bootstrap.json")
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
		file.Close()
		return invalidBootstrap
	}
	b, err := io.ReadAll(io.LimitReader(file, 65537))
	if closeErr := file.Close(); closeErr != nil {
		return closeErr
	}
	if err != nil || len(b) > 65536 {
		return invalidBootstrap
	}
	var wire struct {
		Version                    int
		Nonce, AuthTag, Ciphertext string
	}
	if json.Unmarshal(b, &wire) != nil || wire.Version != 1 {
		return invalidBootstrap
	}
	vault := a.Vault
	if vault == nil {
		key, e := secrets.Key()
		if e != nil {
			return e
		}
		vault, e = secrets.New(key)
		if e != nil {
			return e
		}
	}
	var o object
	if err = vault.Decode(secrets.Envelope{Ciphertext: wire.Ciphertext, Nonce: wire.Nonce, Tag: wire.AuthTag}, &o); err != nil {
		return err
	}
	for k := range o {
		switch k {
		case "name", "model", "baseUrl", "apiKey", "timeoutSeconds", "enabled":
		default:
			return invalidBootstrap
		}
	}
	name, model, key := field(o, "name"), field(o, "model"), field(o, "apiKey")
	if !validText(name, 1, 100) || !validText(model, 1, 120) || !validText(key, 1, 4096) || strings.TrimSpace(key) == "" {
		return invalidBootstrap
	}
	endpoint, err := providerURL(field(o, "baseUrl"))
	if err != nil {
		return err
	}
	timeout := 60
	if raw, ok := o["timeoutSeconds"]; ok {
		n, ok := raw.(float64)
		if !ok || n != float64(int(n)) || n < 5 || n > 180 {
			return invalidBootstrap
		}
		timeout = int(n)
	}
	enabled, explicit := o["enabled"].(bool)
	if _, has := o["enabled"]; has && !explicit {
		return invalidBootstrap
	}
	tx, err := a.Database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := &request{Request: (&http.Request{}).WithContext(ctx), api: a, tx: tx}
	if err = q.lock("ai:provider-selection-lock"); err != nil {
		return err
	}
	if err = q.row("select id from users where role='ADMIN' and status='ACTIVE' order by created_at,id limit 1").Scan(&q.user.ID); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	var exists bool
	if err = q.row("select exists(select 1 from ai_providers where name=? and base_url=? and model=?)", name, endpoint, model).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if !explicit {
			if err = q.row("select not exists(select 1 from ai_providers p left join credentials c on c.id=p.credential_id where p.enabled=1 or c.status='ACTIVE')").Scan(&enabled); err != nil {
				return err
			}
		}
		en, e := vault.Seal(map[string]string{"apiKey": key})
		if e != nil {
			return e
		}
		cred, id, t := uuid.NewString(), uuid.NewString(), now()
		if _, err = q.exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,key_version,metadata_json,status,created_by,created_at,updated_at) values(?,?,'API_KEY',?,?,?,'v1','{}','ACTIVE',?,?,?)", cred, "AI · "+name, en.Ciphertext, en.Nonce, en.Tag, q.user.ID, t, t); err != nil {
			return err
		}
		if err = q.audit("credential.create", "credential", cred, nil); err != nil {
			return err
		}
		active := 0
		if enabled {
			active = 1
			if _, err = q.exec("update ai_providers set enabled=0 where enabled=1"); err != nil {
				return err
			}
		}
		if _, err = q.exec("insert into ai_providers(id,name,base_url,model,credential_id,timeout_seconds,enabled,created_at) values(?,?,?,?,?,?,?,?)", id, name, endpoint, model, cred, timeout, active, t); err != nil {
			return err
		}
		if err = q.audit("ai.provider.create", "ai_provider", id, object{"enabled": enabled}); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return removeImportedEnvelope(ctx, path, info)
}

func removeImportedEnvelope(ctx context.Context, path string, imported os.FileInfo) error {
	const sharingViolation = syscall.Errno(32) // Windows ERROR_SHARING_VIOLATION.
	for attempt := 0; ; attempt++ {
		current, err := os.Lstat(path)
		if err == nil {
			if !os.SameFile(imported, current) {
				return nil
			}
			err = os.Remove(path)
		}
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		// A second initializer may still have the envelope open. Recheck its
		// identity before each retry so a replacement is left for the next import.
		if runtime.GOOS != "windows" || !errors.Is(err, sharingViolation) || attempt >= 6 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After((10 * time.Millisecond) << attempt):
		}
	}
}
