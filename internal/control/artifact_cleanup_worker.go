package control

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/google/uuid"
)

type cleanupClaim struct {
	Job, Group, Lease string
	IDs               []string
	Remove            bool
	Cycle             int64
}

type cleanupDecision struct {
	actor   string
	rows    []object
	shared  bool
	blocked string
}

type cleanupOutcome struct{ status, reason string }

func cleanupDefer(reason string) cleanupOutcome { return cleanupOutcome{"RETRY", reason} }
func cleanupKeep(reason string) cleanupOutcome  { return cleanupOutcome{"RETAINED", reason} }
func cleanupDone() cleanupOutcome               { return cleanupOutcome{"DELETED", ""} }

var errCleanupClaim = errors.New("清理租约或实物身份已变化")

type cleanupGuard func(context.Context, *sql.Tx) error

// The lease exceeds the hard processing deadline. A replacement worker always
// checks every ownership marker again, including after a lost deletion receipt.
func (a *API) ArtifactCleanupSweep(guard cleanupGuard) func(context.Context, int64) error {
	return func(ctx context.Context, _ int64) error {
		q := a.recoveryRequest(ctx)
		claim, err := q.claimCleanup(guard)
		if err != nil || claim == nil {
			return err
		}
		work, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		w := a.recoveryRequest(work)
		result, archives, decision := w.processCleanup(*claim, guard)
		if work.Err() != nil {
			result = cleanupDefer("核对超时或中断，请重新核查实物")
		}
		return q.finishCleanup(*claim, decision, result, archives, guard)
	}
}

func (q *request) cleanupTransaction(guard cleanupGuard, f func() error) error {
	_, err := q.jobTransaction(func() (any, error) {
		if guard != nil {
			if err := guard(q.Context(), q.tx); err != nil {
				return nil, err
			}
		}
		if err := q.graphLock(); err != nil {
			return nil, err
		}
		return nil, f()
	})
	return err
}

const dueCleanup = `(status in ('PENDING','RETRY') and available_at<=? or status='RUNNING' and lease_until<=?)`

func (q *request) claimCleanup(guard cleanupGuard) (*cleanupClaim, error) {
	var claim *cleanupClaim
	// Avoid a write transaction on idle installations.
	var due bool
	at := now()
	if err := q.row("select exists(select 1 from artifact_cleanup_items where "+dueCleanup+")", at, at).Scan(&due); err != nil || !due {
		return nil, err
	}
	err := q.cleanupTransaction(guard, func() error {
		c := &cleanupClaim{Lease: uuid.NewString()}
		err := q.row("select job_id,group_key from artifact_cleanup_items where "+dueCleanup+" order by updated_at,instance_id limit 1", at, at).Scan(&c.Job, &c.Group)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		entries, err := q.rows(`update artifact_cleanup_items set status='RUNNING',attempts=attempts+1,cycle_attempts=cycle_attempts+1,
  available_at=null,lease_id=?,lease_until=?,updated_at=? where job_id=? and group_key=? and `+dueCleanup+` returning instance_id,action,cycle_attempts`,
			c.Lease, at+150000, at, c.Job, c.Group, at, at)
		if err != nil || len(entries) == 0 {
			return err
		}
		for _, r := range entries {
			c.IDs = append(c.IDs, field(r, "instance_id"))
			c.Cycle = max(c.Cycle, r["cycle_attempts"].(int64))
			c.Remove = c.Remove || r["action"] == "REMOVE"
		}
		slices.Sort(c.IDs)
		claim = c
		return nil
	})
	return claim, err
}

func (q *request) cleanupDecision(c cleanupClaim) (cleanupDecision, error) {
	var d cleanupDecision
	var owned int
	err := q.row("select count(*) from artifact_cleanup_items where job_id=? and group_key=? and status='RUNNING' and lease_id=? and lease_until>?", c.Job, c.Group, c.Lease, now()).Scan(&owned)
	if err != nil {
		return d, err
	}
	if owned != len(c.IDs) {
		return d, errCleanupClaim
	}
	var actor sql.NullString
	err = q.row(`select u.id from artifact_cleanup_jobs j left join users u on u.id=j.authorized_by and u.status='ACTIVE' and u.must_change_password=0 and u.role='ADMIN' where j.id=?`, c.Job).Scan(&actor)
	if err != nil {
		return d, err
	}
	if !actor.Valid {
		d.blocked = "申请人已失去清理权限"
		return d, nil
	}
	d.actor = actor.String
	refs := make([]cleanupRef, len(c.IDs))
	for i, id := range c.IDs {
		refs[i] = cleanupRef{id, id}
	}
	d.rows, err = q.cleanupRows(refs)
	if err != nil {
		return d, err
	}
	peers, err := q.cleanupPeerGroups(d.rows)
	if err != nil {
		return d, err
	}
	protected, err := q.deploymentAndTaskArtifacts()
	if err != nil {
		return d, err
	}
	graph, err := q.graphArtifactIDs(d.rows)
	if err != nil {
		return d, err
	}
	d.shared = slices.ContainsFunc(peers[c.Group].ids, func(id string) bool { return !slices.Contains(c.IDs, id) })
	for _, row := range d.rows {
		key, _ := cleanupIdentity(row)
		if key != c.Group || row["lifecycle_state"] != "CLEANING" {
			d.blocked = "实例已变更或退出清理"
			return d, nil
		}
		// Ignore only this job's own reservation. All other protections still apply.
		row["lifecycle_state"] = "ACTIVE"
		reason := cleanupBlockReason(row, false, protected, graph)
		row["lifecycle_state"] = "CLEANING"
		if reason != "" {
			d.blocked = reason
			return d, nil
		}
	}
	return d, nil
}

func (q *request) processCleanup(c cleanupClaim, guard cleanupGuard) (cleanupOutcome, []cleanupArchive, cleanupDecision) {
	var d cleanupDecision
	err := q.cleanupTransaction(guard, func() error {
		var err error
		d, err = q.cleanupDecision(c)
		return err
	})
	if err != nil {
		return cleanupDefer("无法核对清理凭据或保护状态"), nil, d
	}
	if d.blocked != "" {
		return cleanupKeep(d.blocked), nil, d
	}
	fence := func() error {
		return q.cleanupTransaction(guard, func() error {
			current, err := q.cleanupDecision(c)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(d, current) {
				return errCleanupClaim
			}
			return nil
		})
	}
	archives, err := q.checkedArchives(c.IDs, d.rows)
	if err != nil {
		return cleanupDefer("管理端归档身份无法核实"), nil, d
	}
	if !c.Remove || d.shared {
		return cleanupOutcome{"DELETED", "已解除共享或外部引用，实物保留"}, archives, d
	}
	if err = fence(); err != nil {
		return cleanupDefer("保护条件已变化，请重新核查"), nil, d
	}
	var physical object
	var row object
	for _, r := range d.rows {
		if field(r, "physical_json") == "" {
			continue
		}
		p, err := parseObject(r["physical_json"])
		if err != nil || p["owner"] != "MANAGED" || artifactLocationKey(p) != field(r, "physical_key") {
			return cleanupKeep("实物位置或归属发生变化"), nil, d
		}
		if row != nil && !sameCleanupObject(physical, p) {
			return cleanupKeep("共享实物的身份记录不一致"), nil, d
		}
		physical, row = p, r
	}
	if row == nil {
		return cleanupDone(), archives, d
	}
	return q.removeManagedArtifact(row, physical, fence), archives, d
}

func (q *request) finishCleanup(c cleanupClaim, d cleanupDecision, result cleanupOutcome, archives []cleanupArchive, guard cleanupGuard) error {
	return q.cleanupTransaction(guard, func() error {
		current, err := q.cleanupDecision(c)
		if err != nil {
			return err
		}
		if current.blocked != "" && result.status != "DELETED" {
			result = cleanupKeep(current.blocked)
		} else if !reflect.DeepEqual(d, current) {
			result = cleanupDefer("清理期间保护状态变化，需重新核实")
		}
		at := now()
		if result.status == "DELETED" {
			for _, a := range archives {
				if err := q.unlinkCheckedArchive(a, c.IDs, at); err != nil {
					result = cleanupDefer("无法清理管理端归档")
					break
				}
			}
		}
		if result.status != "RETRY" {
			if result.status == "DELETED" {
				_, err = q.exec("update artifacts set lifecycle_state='DELETED',pruned_at=? where lifecycle_state='CLEANING' and id in ("+q.listParam()+")", at, encode(c.IDs))
			} else {
				_, err = q.exec("update artifacts set lifecycle_state='ACTIVE' where lifecycle_state='CLEANING' and id in ("+q.listParam()+")", encode(c.IDs))
			}
			if err != nil {
				return err
			}
		}
		var due any
		if result.status == "RETRY" && c.Cycle < 5 {
			due = at + (int64(15000) << (c.Cycle - 1))
		}
		r, err := q.exec("update artifact_cleanup_items set status=?,reason=?,lease_id=null,lease_until=null,available_at=?,updated_at=? where status='RUNNING' and job_id=? and lease_id=? and lease_until>?", result.status, optionalString(result.reason), due, at, c.Job, c.Lease, at)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || int(n) != len(c.IDs) {
			return errCleanupClaim
		}
		q.user.ID = current.actor
		return q.audit("artifact.cleanup.result", "artifact-cleanup", c.Job, object{"instanceIds": c.IDs, "status": result.status, "reason": result.reason})
	})
}
