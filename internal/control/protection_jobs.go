package control

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/Yui100901/veyops/internal/schedule"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) protectionJobRoutes(r chi.Router) {
	for suffix, kind := range map[string]string{"/backups": "BACKUP", "/copies/{copy}/verify": "VERIFY", "/cleanup": "CLEANUP"} {
		a.route(r, "POST", protectionPath+suffix, 201, operator, func(q *request) (any, error) {
			p, s, e := q.protectionScope(true)
			if e != nil {
				return nil, e
			}
			copyID := ""
			if kind == "VERIFY" {
				copyID, e = resourceParam(q, "copy")
				if e != nil {
					return nil, e
				}
			}
			task, e := q.queueProtection(p, s, kind, copyID, "MANUAL", now())
			return object{"taskId": task}, e
		})
	}
	a.route(r, "PATCH", protectionPath+"/copies/{copy}/pin", 200, operator, func(q *request) (any, error) {
		_, s, e := q.protectionScope(true)
		if e != nil {
			return nil, e
		}
		id, e := resourceParam(q, "copy")
		if e != nil {
			return nil, e
		}
		b, e := q.body("pinned")
		if e != nil {
			return nil, e
		}
		pin, ok := b["pinned"].(bool)
		if !ok {
			return nil, reject(400, "固定标志无效")
		}
		var status string
		if e = q.row("select status from service_protection_copies where service_id=? and id=?", s, id).Scan(&status); errors.Is(e, sql.ErrNoRows) {
			return nil, reject(404, "未找到副本")
		} else if e != nil {
			return nil, e
		}
		if status != "AVAILABLE" {
			return nil, reject(409, "只能固定可用副本")
		}
		if _, e = q.exec("update service_protection_copies set pinned=? where service_id=? and id=?", flag(pin), s, id); e != nil {
			return nil, e
		}
		return object{"pinned": pin}, q.audit("service-protection.pin", "service", s, object{"copyId": id, "pinned": pin})
	})
}

const removableProtection = `select c.id,c.vault_json from service_protection_copies c left join service_protection_jobs a on a.task_id=c.delete_task_id
where c.service_id=? and c.status in ('AVAILABLE','DELETING') and c.pinned=0 and c.created_at<=?
and c.id not in(select b.id from service_protection_copies b join tasks t on t.id=b.task_id where b.service_id=c.service_id and b.status='AVAILABLE' and t.status='SUCCESS' order by b.created_at desc,b.id desc limit 1)
and c.id not in(select v.id from service_protection_copies v where v.service_id=c.service_id and v.status='AVAILABLE' and v.last_verified_at is not null order by v.last_verified_at desc,v.id desc limit 1)
and not exists(select 1 from service_protection_jobs j join tasks t on t.id=j.task_id where j.copy_id=c.id and j.kind='VERIFY' and t.status in ('PENDING','RUNNING','CANCEL_REQUESTED'))
order by coalesce(a.created_at,0),c.status,c.created_at,c.id limit 32`

func savedVaultTarget(raw any, current object) (object, error) {
	v, e := parseObject(raw)
	if e != nil {
		return nil, e
	}
	saved := obj(v["target"])
	if field(saved, "id") == "" || field(saved, "hostKeyFingerprint") == "" {
		return nil, reject(409, "副本缺少存储主机身份")
	}
	if saved["id"] == current["id"] && saved["hostKeyFingerprint"] == current["hostKeyFingerprint"] {
		return current, nil
	}
	return saved, nil
}
func (q *request) queueProtection(project, service, kind, selected, trigger string, scanAt int64) (string, error) {
	var raw string
	e := q.row("select config_json from service_protection_configs where service_id=? and project_id=?", service, project).Scan(&raw)
	if errors.Is(e, sql.ErrNoRows) {
		return "", reject(404, "尚未配置服务数据保护")
	}
	if e != nil {
		return "", e
	}
	config, e := parseObject(raw)
	if e != nil {
		return "", e
	}
	query := "select j.task_id from service_protection_jobs j join tasks t on t.id=j.task_id where j.service_id=? and j.kind=? and t.status in ('PENDING','RUNNING','CANCEL_REQUESTED')"
	args := []any{service, kind}
	if kind == "VERIFY" {
		query += " and j.copy_id=?"
		args = append(args, selected)
	}
	var existing string
	e = q.row(query+" order by j.created_at,j.task_id limit 1", args...).Scan(&existing)
	if e == nil {
		return existing, nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return "", e
	}
	source := obj(at(config, "source", "target"))
	vault := obj(at(config, "storage", "target"))
	validation := obj(at(config, "validation", "target"))
	var copyID, validationID any
	var hosts []object
	cleanIDs := []string{}
	switch kind {
	case "BACKUP":
		if sameProtectionHost(source, vault) {
			return "", reject(409, "备份需要独立存储服务器")
		}
		hosts = []object{source, vault}
		copyID = uuid.NewString()
	case "VERIFY":
		if len(validation) == 0 || sameProtectionHost(validation, source) {
			return "", reject(400, "请配置隔离验证数据库")
		}
		var status, original string
		e = q.row("select status,vault_json from service_protection_copies where id=? and service_id=?", selected, service).Scan(&status, &original)
		if errors.Is(e, sql.ErrNoRows) {
			return "", reject(404, "未找到副本")
		}
		if e != nil {
			return "", e
		}
		if status != "AVAILABLE" {
			return "", reject(409, "副本已删除或正在清理")
		}
		storage, e := savedVaultTarget(original, vault)
		if e != nil {
			return "", e
		}
		hosts = []object{source, storage, validation}
		copyID = selected
		validationID = validation["id"]
	case "CLEANUP":
		if !inRange(config["retentionDays"], 1, 3650, true) {
			return "", reject(409, "保留策略无效")
		}
		days := int64(config["retentionDays"].(float64))
		rows, e := q.rows(removableProtection, service, scanAt-days*86400000)
		if e != nil {
			return "", e
		}
		for _, r := range rows {
			h, e := savedVaultTarget(r["vault_json"], vault)
			if e != nil {
				return "", e
			}
			hosts = append(hosts, h)
			cleanIDs = append(cleanIDs, field(r, "id"))
		}
		if len(hosts) == 0 {
			if trigger == "RETENTION" {
				return "", nil
			}
			hosts = []object{vault}
		}
	default:
		return "", errors.New("unknown protection job")
	}
	pins := map[string]string{}
	bound := cleanIDs
	if kind == "VERIFY" {
		bound = []string{selected}
	}
	for _, id := range bound {
		var physical, vault, storage string
		if e := q.row("select physical_json,vault_json,storage_server_id from service_protection_copies where service_id=? and id=?", service, id).Scan(&physical, &vault, &storage); e != nil {
			return "", e
		}
		pins[id] = selectionHash([]any{physical, vault, storage})
	}
	targets := []sshTarget{}
	seen := map[string]bool{}
	for _, h := range hosts {
		var t sshTarget
		if e = decodeProtectionTarget(h, &t); e != nil {
			return "", e
		}
		if !seen[t.ID] {
			seen[t.ID] = true
			targets = append(targets, t)
		}
	}
	titles := map[string]string{"BACKUP": "备份服务 PostgreSQL", "VERIFY": "验证 PostgreSQL 副本恢复", "CLEANUP": "清理到期 PostgreSQL 副本"}
	task, e := q.enqueueOperation(operationSubmission{kind: "SERVICE_PROTECTION", name: titles[kind], project: project, service: service, targets: targets, payload: object{"serviceProtection": object{"action": kind, "trigger": trigger, "copyId": copyID}, "steps": []any{}, "strategy": "PARALLEL", "maxParallel": len(targets), "failurePolicy": "STOP", "timeout": 3600}})
	if e != nil {
		return "", e
	}
	if _, e = q.exec("insert into service_protection_jobs(task_id,service_id,kind,copy_id,snapshot_json,created_at,validation_server_id) values(?,?,?,?,?,?,?)", task, service, kind, copyID, encode(object{"config": config, "cleanupIds": cleanIDs, "trigger": trigger, "copyPins": pins}), now(), validationID); e != nil {
		return "", e
	}
	return task, q.audit("service-protection.queue", "service", service, object{"kind": kind, "copyId": copyID, "trigger": trigger, "taskId": task})
}
func decodeProtectionTarget(h object, t *sshTarget) error {
	t.ID = field(h, "id")
	t.Name = field(h, "name")
	t.Host = field(h, "host")
	t.Username = field(h, "username")
	t.CredentialID = field(h, "credentialId")
	t.Fingerprint = field(h, "hostKeyFingerprint")
	t.Nonce = field(h, "credentialNonce")
	if t.ID == "" || t.Host == "" || t.Username == "" || t.CredentialID == "" || t.Nonce == "" || t.Fingerprint == "" || !inRange(h["port"], 1, 65535, true) {
		return reject(409, "保护配置中的 SSH 身份无效")
	}
	t.Port = int(h["port"].(float64))
	return nil
}
func (a *API) AdvanceProtection(ctx context.Context, at int64) error {
	req, e := http.NewRequestWithContext(ctx, "GET", "/", nil)
	if e != nil {
		return e
	}
	q := &request{Request: req, api: a}
	var errs []error
	for _, fieldName := range []string{"next_at", "cleanup_at"} {
		rows, e := q.rows("select c.service_id,c.project_id,c.revision,c."+fieldName+" as due from service_protection_configs c join services s on s.id=c.service_id and s.project_id=c.project_id join projects p on p.id=c.project_id where s.archived_at is null and p.deleted_at is null and c."+fieldName+"<=? order by c."+fieldName+",c.service_id limit 16", at)
		if e != nil {
			return e
		}
		for _, r := range rows {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			_, e = q.jobTransaction(func() (any, error) {
				p, s := field(r, "project_id"), field(r, "service_id")
				locked, e := q.exec("update services set updated_at=updated_at where id=? and project_id=? and archived_at is null and exists(select 1 from projects where id=? and deleted_at is null)", s, p, p)
				if e != nil {
					return nil, e
				}
				if n, e := locked.RowsAffected(); n != 1 || e != nil {
					return nil, e
				}
				var raw, owner string
				e = q.row("select config_json,owner_id from service_protection_configs where service_id=? and revision=? and "+fieldName+"=?", s, r["revision"], r["due"]).Scan(&raw, &owner)
				if errors.Is(e, sql.ErrNoRows) {
					return nil, nil
				}
				if e != nil {
					return nil, e
				}
				kind, trigger := "CLEANUP", "RETENTION"
				var next any = at + 86400000
				if fieldName == "next_at" {
					c, e := parseObject(raw)
					if e != nil {
						return nil, e
					}
					cron := strings.TrimSpace(field(c, "cron"))
					if cron == "" {
						_, e = q.exec("update service_protection_configs set next_at=null where service_id=?", s)
						return nil, e
					}
					kind, trigger = "BACKUP", "SCHEDULED"
					next, e = (schedule.Timing{Type: "CRON", TimeZone: field(c, "timeZone"), Cron: cron}).Next(at, at)
					if e != nil {
						return nil, e
					}
				}
				q.user = User{ID: owner}
				if _, e = q.queueProtection(p, s, kind, "", trigger, at); e != nil {
					return nil, e
				}
				_, e = q.exec("update service_protection_configs set "+fieldName+"=? where service_id=? and revision=? and "+fieldName+"=?", next, s, r["revision"], r["due"])
				return nil, e
			})
			if e != nil {
				errs = append(errs, e)
				_, err := q.exec("update service_protection_configs set "+fieldName+"=? where service_id=? and revision=? and "+fieldName+"=?", at+60000, r["service_id"], r["revision"], r["due"])
				if err != nil {
					return err
				}
			}
		}
	}
	return errors.Join(errs...)
}
