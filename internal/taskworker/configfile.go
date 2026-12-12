package taskworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Yui100901/veyops/internal/configfile"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/google/uuid"
)

// ConfigureFiles enables the existing reviewed/confirmed file task protocol.
func (h *Host) ConfigureFiles(v *secrets.Vault) { h.vault = v; h.queue.ConfigFiles = true }
func (h *Host) configChange(ctx context.Context, j *Job, b Binding) Result {
	q := h.queue
	var change, preview, original, path, validation, digest, roster, source string
	var allowed bool
	e := q.db.QueryRowContext(ctx, q.sql(`select c.id,p.id,coalesce(c.restore_of,''),p.path,p.validation,p.source_digest,p.targets_json,coalesce(p.encrypted_source,''),u.status='ACTIVE' and u.role in ('ADMIN','OPERATOR')
 from config_file_changes c join config_file_previews p on p.id=c.preview_id join tasks t on t.id=c.task_id join users u on u.id=t.created_by where c.task_id=$1 and c.server_id=$2 and c.result is null`), j.ID, b.Target.ID).Scan(&change, &preview, &original, &path, &validation, &digest, &roster, &source, &allowed)
	if e != nil {
		return failed("", "缺少已确认的文件操作记录")
	}
	var hosts []struct {
		Target  Target
		Reading configfile.Reading
	}
	reply := configfile.Reply{Status: "CONFLICT"}
	if allowed && json.Unmarshal([]byte(roster), &hosts) == nil {
		for _, host := range hosts {
			// The preview and the submitted ledger must describe the same SSH identity.
			t := host.Target
			s := b.Target
			if t.ID != s.ID || t.Username != s.Username || t.Host != s.Host || t.Port != s.Port || t.CredentialID != s.CredentialID || t.CredentialNonce != s.CredentialNonce || t.HostKeyFingerprint != s.HostKeyFingerprint {
				continue
			}
			req := configfile.Request{Action: "restore", Path: path, Operation: original}
			if original == "" {
				content, e := h.vault.OpenConfigSource(preview, source)
				if e != nil || fmt.Sprintf("%x", sha256.Sum256([]byte(content))) != digest {
					reply.Status = "FAILED"
					break
				}
				req = configfile.Request{Action: "apply", Path: path, Operation: change, Expected: &host.Reading, Content: &content, Create: host.Reading.State == "MISSING", Validation: validation}
			}
			reply = configfile.ExchangeFile(ctx, req, func(ctx context.Context, input []byte) ([]byte, error) {
				var out bytes.Buffer
				check := func(ctx context.Context) error {
					return q.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
						var ok bool
						e := tx.QueryRowContext(ctx, q.sql("select exists(select 1 from users u join tasks t on t.created_by=u.id where t.id=$1 and u.status='ACTIVE' and u.role in ('ADMIN','OPERATOR'))"), j.ID).Scan(&ok)
						if e == nil && !ok {
							return errors.New("操作者权限已变化")
						}
						return e
					})
				}
				r := sshRun(ctx, q, h.vault, t, configfile.Command, input, func(p []byte) error {
					if out.Len()+len(p) > 4096 {
						return errors.New("文件操作响应过大")
					}
					_, e := out.Write(p)
					return e
				}, check, nil)
				if r.Status != "SUCCESS" {
					return nil, errors.New("未收到文件操作回执")
				}
				return out.Bytes(), nil
			})
			break
		}
	}
	e = q.change(ctx, j, true, func(tx *sql.Tx, _ string) error {
		if e := one(tx.ExecContext(ctx, q.sql("update config_file_changes set result=$1 where id=$2 and task_id=$3 and result is null"), reply.Status, change, j.ID)); e != nil {
			return e
		}
		details, _ := json.Marshal(map[string]any{"serverId": b.Target.ID, "status": reply.Status, "digest": reply.Digest})
		_, e := tx.ExecContext(ctx, q.sql("insert into audit_logs(id,actor_type,action,resource_type,resource_id,details_json,created_at) values($1,'SYSTEM','config-file.result','task',$2,$3,$4)"), uuid.NewString(), j.ID, string(details), q.now())
		return e
	})
	if e != nil || reply.Status == "UNKNOWN" {
		return uncertain("未确认文件操作回执，请核对目标")
	}
	if reply.Status == "APPLIED" || reply.Status == "RESTORED" {
		return success()
	}
	return failed("", "配置文件操作未完成："+reply.Status)
}
