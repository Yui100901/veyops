package control

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"regexp"
	"slices"

	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
)

// The original service-protection contract reports a closed set of codes.
// SSH diagnostics and PostgreSQL errors can contain credentials or table data.
type protectionError string

func (e protectionError) Error() string { return string(e) }

const (
	pgAuth      protectionError = "AUTHORIZATION_CHANGED"
	pgIsolation protectionError = "ISOLATION_FAILED"
	pgIntegrity protectionError = "INTEGRITY_FAILED"
	pgBackup    protectionError = "BACKUP_FAILED"
	pgStorage   protectionError = "STORAGE_FAILED"
	pgRestore   protectionError = "RESTORE_FAILED"
	pgCleanup   protectionError = "CLEANUP_FAILED"
)

func pgFailure(err error, fallback protectionError) protectionError {
	var code protectionError
	if errors.As(err, &code) {
		switch code {
		case pgAuth, pgIsolation, pgIntegrity, pgBackup, pgStorage, pgRestore, pgCleanup, "CHECK_FAILED", "TOOL_VERSION_MISMATCH":
			return code
		}
	}
	return fallback
}

type protectionWork struct {
	api                                                      *API
	job                                                      *taskworker.Job
	fence                                                    taskworker.ProtectionStage
	actor, project, service, kind, copyID, trigger, snapshot string
	config, pins                                             object
	cleanupIDs                                               []any
	targets                                                  map[string]sshTarget
	archive, storage                                         object
	verifiedDB                                               string
	uncertain                                                bool
}

func (a *API) ProtectService(ctx context.Context, j *taskworker.Job, bindings []taskworker.Binding, fence taskworker.ProtectionStage) (taskworker.ProtectionCommit, taskworker.Result) {
	w := &protectionWork{api: a, job: j, fence: fence, targets: map[string]sshTarget{}}
	for _, b := range bindings {
		w.targets[b.Target.ID] = snapshotTarget(b)
	}
	q := a.recoveryRequest(ctx)
	err := q.row(`select t.created_by,t.project_id,j.service_id,j.kind,coalesce(j.copy_id,''),j.snapshot_json
 from service_protection_jobs j join tasks t on t.id=j.task_id and t.service_id=j.service_id
 where t.id=? and t.task_type='SERVICE_PROTECTION'`, j.ID).Scan(&w.actor, &w.project, &w.service, &w.kind, &w.copyID, &w.snapshot)
	if err != nil {
		return nil, taskworker.Result{}
	}
	err = w.execute(ctx)
	var code any
	exit := 0
	result := taskworker.Result{Status: "SUCCESS", Exit: &exit}
	if err != nil {
		exit = 1
		result.Status = "FAILED"
		result.Message = string(pgFailure(err, pgAuth))
		code = result.Message
		if w.uncertain {
			result.Status = "NEEDS_ATTENTION"
		}
	}
	return func(ctx context.Context, tx *sql.Tx) error {
		q := w.request(ctx, tx)
		if err := w.lock(q); err != nil {
			return err
		}
		if code == nil {
			if err := w.validate(q); err != nil {
				return err
			}
			if err := w.publish(q); err != nil {
				return err
			}
		}
		if err := protectionOne(q.exec("update service_protection_jobs set error_code=? where service_id=? and task_id=? and snapshot_json=?", code, w.service, j.ID, w.snapshot)); err != nil {
			return err
		}
		return q.audit("service-protection.result", "service", w.service, object{"taskId": j.ID, "kind": w.kind, "copyId": optionalString(w.copyID), "errorCode": code})
	}, result
}

func protectionOne(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return pgAuth
	}
	return nil
}

func (w *protectionWork) request(ctx context.Context, tx *sql.Tx) *request {
	q := w.api.recoveryRequest(ctx)
	q.tx = tx
	q.user.ID = w.actor
	return q
}

func (w *protectionWork) lock(q *request) error {
	return protectionOne(q.exec("update services set updated_at=updated_at where id=? and project_id=?", w.service, w.project))
}

func (w *protectionWork) stage(ctx context.Context, name string, fn func(*request) error) error {
	return w.fence(ctx, name, func(tx *sql.Tx) error {
		q := w.request(ctx, tx)
		if err := w.lock(q); err != nil {
			return err
		}
		if err := w.validate(q); err != nil {
			return err
		}
		if name != "" {
			if err := q.audit("service-protection.stage", "service", w.service, object{"taskId": w.job.ID, "copyId": optionalString(w.copyID), "stage": name}); err != nil {
				return err
			}
		}
		if fn != nil {
			return fn(q)
		}
		return nil
	})
}

func (w *protectionWork) execute(ctx context.Context) error {
	snapshot, err := parseObject(w.snapshot)
	if err != nil {
		return pgAuth
	}
	w.trigger = field(snapshot, "trigger")
	w.config = obj(snapshot["config"])
	w.pins = obj(snapshot["copyPins"])
	w.cleanupIDs = items(snapshot["cleanupIds"])
	payload, err := parseObject(string(w.job.Raw))
	action := obj(payload["serviceProtection"])
	if err != nil || action["trigger"] != w.trigger || action["action"] != w.kind || field(action, "copyId") != w.copyID ||
		w.config == nil || len(w.cleanupIDs) > 32 || !(w.trigger == "MANUAL" || w.trigger == "SCHEDULED" && w.kind == "BACKUP" || w.trigger == "RETENTION" && w.kind == "CLEANUP") {
		return pgAuth
	}
	if err := w.stage(ctx, "", nil); err != nil {
		return err
	}
	switch w.kind {
	case "BACKUP":
		if !pgCopyID(w.copyID) || sameProtectionHost(obj(at(w.config, "source", "target")), obj(at(w.config, "storage", "target"))) {
			return pgIsolation
		}
		w.storage = obj(w.config["storage"])
		return w.backup(ctx)
	case "VERIFY":
		if !pgCopyID(w.copyID) || sameProtectionHost(obj(at(w.config, "source", "target")), obj(at(w.config, "validation", "target"))) {
			return pgIsolation
		}
		if err := w.stage(ctx, "INSPECT_COPY", func(q *request) error {
			var err error
			w.archive, w.storage, err = w.copy(q, w.copyID, false)
			return err
		}); err != nil {
			return err
		}
		return w.verify(ctx)
	case "CLEANUP":
		if w.copyID != "" || !inRange(w.config["retentionDays"], 1, 3650, true) {
			return pgAuth
		}
		return w.cleanup(ctx)
	}
	return pgAuth
}

// Recheck the bound registration, account and configuration at each remote
// boundary. Approval for automatic work is tied to the current SSH nonce.
func (w *protectionWork) validate(q *request) error {
	var raw, owner string
	err := q.row(`select c.config_json,c.owner_id from tasks t join users u on u.id=t.created_by join projects p on p.id=t.project_id
 join services s on s.id=t.service_id and s.project_id=p.id join service_protection_configs c on c.service_id=s.id and c.project_id=p.id
 join service_protection_jobs j on j.service_id=s.id and j.task_id=t.id
 where t.id=? and t.project_id=? and t.service_id=? and t.created_by=? and t.payload_json=? and t.status='RUNNING'
 and t.deleted_at is null and u.status='ACTIVE' and u.role in ('OPERATOR','ADMIN') and u.must_change_password=0
 and s.archived_at is null and p.deleted_at is null and p.id<>? and s.slug<>'_veyops_artifacts'
 and j.kind=? and coalesce(j.copy_id,'')=? and j.snapshot_json=?`,
		w.job.ID, w.project, w.service, w.actor, string(w.job.Raw), systemProject, w.kind, w.copyID, w.snapshot).Scan(&raw, &owner)
	config, e := parseObject(raw)
	if err != nil || e != nil || !reflect.DeepEqual(config, w.config) || w.trigger != "MANUAL" && owner != w.actor {
		return pgAuth
	}
	// A retention batch can span multiple historical storage hosts. Check
	// those individually in copy so one retired host cannot block the rest.
	if w.kind != "CLEANUP" || len(w.cleanupIDs) == 0 {
		for id, t := range w.targets {
			host, err := q.protectionHost(id, w.trigger != "MANUAL")
			if err != nil || !protectionMatches(t, host) {
				return pgAuth
			}
		}
	}
	if w.kind != "CLEANUP" {
		endpoints := []string{"source"}
		if w.kind == "VERIFY" {
			endpoints = append(endpoints, "validation")
		}
		for _, name := range endpoints {
			ep := obj(config[name])
			if !w.hasTarget(ep) || !pgDBName.MatchString(field(ep, "database")) || !inRange(ep["port"], 1, 65535, true) {
				return pgAuth
			}
			var ok bool
			if err := q.row("select exists(select 1 from credentials where id=? and nonce=? and type='USERNAME_PASSWORD' and status='ACTIVE')", ep["credentialId"], ep["credentialNonce"]).Scan(&ok); err != nil || !ok {
				return pgAuth
			}
		}
	}
	if (w.kind == "BACKUP" || w.kind == "CLEANUP" && len(w.cleanupIDs) == 0) && !w.hasTarget(obj(config["storage"])) {
		return pgAuth
	}
	if w.kind != "BACKUP" && w.archive != nil {
		a, v, err := w.copy(q, field(w.archive, "id"), w.kind == "CLEANUP")
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(a, w.archive) || !reflect.DeepEqual(v, w.storage) {
			return pgIntegrity
		}
	}
	return nil
}

func protectionMatches(t sshTarget, value object) bool {
	if n, ok := value["port"].(int64); ok {
		value["port"] = float64(n)
	}
	var actual sshTarget
	if decodeProtectionTarget(value, &actual) != nil {
		return false
	}
	t.Name, t.Socket, actual.Name = "", "", ""
	return t == actual
}

func (w *protectionWork) hasTarget(v object) bool {
	return protectionMatches(w.targets[field(obj(v["target"]), "id")], obj(v["target"]))
}

func pgCopyID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

var pgSystemID = regexp.MustCompile("^[0-9]{1,20}$")

func (w *protectionWork) copy(q *request, id string, removing bool) (object, object, error) {
	if !pgCopyID(id) {
		return nil, nil, pgIntegrity
	}
	var raw, vault, storageID, status, claim string
	var pinned int
	if err := q.row("select physical_json,vault_json,storage_server_id,status,pinned,coalesce(delete_task_id,'') from service_protection_copies where service_id=? and id=?", w.service, id).Scan(&raw, &vault, &storageID, &status, &pinned, &claim); err != nil {
		return nil, nil, pgIntegrity
	}
	if !removing && status != "AVAILABLE" || removing && (pinned != 0 || status != "AVAILABLE" && status != "DELETING") {
		return nil, nil, pgIntegrity
	}
	if removing && w.archive != nil && (status != "DELETING" || claim != w.job.ID) {
		return nil, nil, pgIntegrity
	}
	if w.pins != nil && w.pins[id] != selectionHash([]any{raw, vault, storageID}) {
		return nil, nil, pgIntegrity
	}
	v, err := parseObject(vault)
	if err != nil || v == nil {
		return nil, nil, pgIntegrity
	}
	target, err := savedVaultTarget(vault, obj(at(w.config, "storage", "target")))
	if err != nil || target["id"] != storageID {
		return nil, nil, pgIntegrity
	}
	v["target"] = target
	if removing {
		host, err := q.protectionHost(storageID, w.trigger != "MANUAL")
		if err != nil || !protectionMatches(w.targets[storageID], host) {
			return nil, nil, pgAuth
		}
	}
	if !w.hasTarget(v) {
		return nil, nil, pgAuth
	}
	a, err := parseObject(raw)
	if err != nil || a["id"] != id || !validProtectionArchive(a, field(v, "directory")) {
		return nil, nil, pgIntegrity
	}
	return a, v, nil
}

func validProtectionArchive(a object, dir string) bool {
	return vaultPath.MatchString(dir) && len(dir) <= 1024 && pgCopyID(field(a, "id")) && a["path"] == dir+"/.veyops-postgres/"+field(a, "id")+".dump" &&
		planHash.MatchString(field(a, "sha256")) && planHash.MatchString(field(a, "sourceHostId")) && planHash.MatchString(field(a, "storageHostId")) &&
		a["sourceHostId"] != a["storageHostId"] && pgSystemID.MatchString(field(a, "sourceSystemId")) && inRange(a["size"], 1, 9007199254740991, true) &&
		(a["dumpMajor"] == nil || inRange(a["dumpMajor"], 10, 999, true))
}

func (w *protectionWork) publish(q *request) error {
	stamp := now()
	switch w.kind {
	case "BACKUP":
		if err := protectionOne(q.exec(`insert into service_protection_copies(id,service_id,task_id,created_at,source_server_id,source_database,storage_server_id,physical_json,vault_json,pinned,status)
 values(?,?,?,?,?,?,?,?,?,0,'AVAILABLE')`, w.copyID, w.service, w.job.ID, stamp, at(w.config, "source", "target", "id"), at(w.config, "source", "database"), at(w.storage, "target", "id"), encode(w.archive), encode(w.storage))); err != nil {
			return err
		}
		return protectionOne(q.exec("update service_protection_configs set cleanup_at=? where service_id=?", stamp, w.service))
	case "VERIFY":
		if err := protectionOne(q.exec("update service_protection_jobs set verified_database=?,verified_at=? where task_id=? and validation_server_id=?", w.verifiedDB, stamp, w.job.ID, at(w.config, "validation", "target", "id"))); err != nil {
			return err
		}
		return protectionOne(q.exec("update service_protection_copies set last_verified_at=? where service_id=? and id=? and status='AVAILABLE'", stamp, w.service, w.copyID))
	}
	return nil
}

func (w *protectionWork) cleanup(ctx context.Context) error {
	var first error
	for _, raw := range w.cleanupIDs {
		id, ok := raw.(string)
		if !ok || !pgCopyID(id) {
			return pgIntegrity
		}
		var a, v object
		var denied error
		err := w.stage(ctx, "", func(q *request) error {
			rows, err := q.rows(removableProtection, w.service, now()-int64(w.config["retentionDays"].(float64))*86400000)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(rows, func(row object) bool { return row["id"] == id }) {
				return nil
			}
			a, v, denied = w.copy(q, id, true)
			// Remember a refused attempt for fair scheduling without changing
			// availability until the host and archive have both been verified.
			update := "update service_protection_copies set delete_task_id=?"
			if denied == nil {
				update += ",status='DELETING'"
			}
			return protectionOne(q.exec(update+" where service_id=? and id=? and pinned=0 and status in ('AVAILABLE','DELETING')", w.job.ID, w.service, id))
		})
		if err != nil {
			return err
		}
		err = denied
		if err == nil && a == nil {
			continue
		}
		if err == nil {
			w.archive, w.storage = a, v
			err = w.remove(ctx, a, v)
		}
		if err != nil {
			w.archive, w.storage = nil, nil
		}
		if err != nil && first == nil {
			first = err
		}
		if e := w.stage(ctx, "", func(q *request) error {
			details := object{"taskId": w.job.ID, "copyId": id}
			if err != nil {
				details["errorCode"] = string(pgFailure(err, pgCleanup))
				return q.audit("service-protection.delete-copy-failed", "service", w.service, details)
			}
			if err := protectionOne(q.exec("update service_protection_copies set status='DELETED' where id=? and service_id=? and delete_task_id=? and status='DELETING' and pinned=0", id, w.service, w.job.ID)); err != nil {
				return err
			}
			return q.audit("service-protection.delete-copy", "service", w.service, details)
		}); e != nil {
			return e
		}
		w.archive, w.storage = nil, nil
	}
	if len(w.cleanupIDs) == 32 {
		next := now()
		if first != nil {
			next += 60000
		}
		if err := w.stage(ctx, "", func(q *request) error {
			return protectionOne(q.exec("update service_protection_configs set cleanup_at=? where service_id=?", next, w.service))
		}); err != nil {
			return err
		}
	}
	return first
}
