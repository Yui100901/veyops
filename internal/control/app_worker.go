package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

func (q *request) appLease(row object) error {
	j, ok := row["worker"].(*taskworker.Job)
	if !ok {
		return taskworker.ErrLease
	}
	query := `select u.id from docker_app_transfers p join tasks t on t.id=p.task_id join users u on u.id=t.created_by
		where p.id=? and t.id=? and t.task_type='APP_TRANSFER' and t.status='RUNNING' and t.deleted_at is null and p.actor_id=u.id and t.payload_json=?
		and t.lease_owner=? and t.attempt_count=? and t.lease_expires_at>? and p.endpoint=? and p.fingerprint=? and p.request_json=?
		and p.engine_id=? and p.kind=? and p.package_id=? and p.server_id=? and t.idempotency_key=?
		and u.status='ACTIVE' and u.must_change_password=0 and u.role in ('ADMIN','OPERATOR')`
	if q.tx != nil && q.api.Database.Dialect == "postgres" {
		query += " for no key update of t,u"
	}
	if err := q.row(query, row["id"], j.ID, string(j.Raw), j.Owner, j.Attempt, now(), row["endpoint"], row["fingerprint"], row["request_json"], row["engine_id"], row["kind"], row["package_id"], row["server_id"], "app-transfer:"+field(row, "id")).Scan(&q.user.ID); err != nil {
		return err
	}
	if q.user.ID != row["actor_id"] {
		return taskworker.ErrLease
	}
	targets, err := q.sshTargets([]string{field(row, "server_id")})
	if err != nil || fleetEndpoint(targets[0]) != row["endpoint"] {
		return taskworker.ErrLease
	}
	return nil
}
func (q *request) appJournal(row object, kind, name, status, detail string) error {
	_, err := q.jobTransaction(func() (any, error) {
		if err := q.appLease(row); err != nil {
			return nil, err
		}
		_, err := q.exec(`insert into docker_app_transfer_items(plan_id,kind,name,status,detail,updated_at) values(?,?,?,?,?,?)
			on conflict(plan_id,kind,name) do update set status=excluded.status,detail=excluded.detail,updated_at=excluded.updated_at`, row["id"], kind, name, status, detail, now())
		return nil, err
	})
	return err
}

func (a *API) AppTransfer(ctx context.Context, j *taskworker.Job, b taskworker.Binding, fence func(context.Context) error) taskworker.Result {
	fail := func(message string) taskworker.Result { return taskworker.Result{Status: "FAILED", Message: message} }
	var p struct{ AppTransferID string }
	if json.Unmarshal(j.Raw, &p) != nil || uuid.Validate(p.AppTransferID) != nil {
		return fail("应用迁移任务快照无效")
	}
	q := a.recoveryRequest(ctx)
	target := snapshotTarget(b)
	rows, err := q.rows("select * from docker_app_transfers where id=? and task_id=? and server_id=?", p.AppTransferID, j.ID, target.ID)
	if err != nil || len(rows) != 1 || rows[0]["endpoint"] != fleetEndpoint(target) {
		return fail("迁移预检或连接已变化")
	}
	row := rows[0]
	row["worker"] = j
	if err = q.appLease(row); err != nil {
		return fail("应用迁移权限或任务已变化")
	}
	select {
	case a.archiveSlots <- struct{}{}:
		defer func() { <-a.archiveSlots }()
	case <-ctx.Done():
		return fail("等待归档处理时任务中断")
	}
	dir, err := appWorkDir()
	if err != nil {
		return fail("应用包处理目录不可用")
	}
	defer os.RemoveAll(dir)
	var unknown bool
	err = q.withDockerSSH(ctx, target, func(conn *transport.SSHClient) error {
		c, err := dockerendpoint.OpenTimeout(target.Socket, conn.DialContext, 30*time.Minute)
		if err != nil {
			return err
		}
		defer c.Close()
		verify := func() error {
			if e := fence(ctx); e != nil {
				return e
			}
			if e := q.appLease(row); e != nil {
				return e
			}
			info, e := c.Info(ctx, client.InfoOptions{})
			if e != nil || info.Info.ID == "" || info.Info.ID != row["engine_id"] {
				return errAppPackage
			}
			return nil
		}
		if err = verify(); err != nil {
			return err
		}
		switch row["kind"] {
		case "BACKUP":
			err = q.backupAppTransfer(ctx, c, row, dir, verify)
		case "RESTORE":
			err = q.restoreAppTransfer(ctx, c, row, dir, verify)
		default:
			return errAppPackage
		}
		if err == nil {
			return nil
		}
		var uncertain uncertainImage
		unknown = errors.As(err, &uncertain)
		journal := func(kind, name, status string) error { return q.appJournal(row, kind, name, status, "") }
		if e := cleanupTransferResources(ctx, c, p.AppTransferID, field(row, "engine_id"), verify, journal); e != nil {
			unknown = true
		}
		return err
	})
	if err != nil {
		if unknown || ctx.Err() != nil {
			return taskworker.Result{Status: "NEEDS_ATTENTION", Message: "迁移结果未确认，请核查任务记录和候选资源"}
		}
		return fail("应用包、来源或目标核查失败，请重新预检")
	}
	code := 0
	return taskworker.Result{Status: "SUCCESS", Exit: &code}
}
