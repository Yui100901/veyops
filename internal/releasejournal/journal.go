// Package releasejournal commits the durable result of a file or Compose release.
package releasejournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/store"
)

type Request struct {
	Op, ID, RunID, TargetID, ServiceID, EnvironmentID, ServerID string
	Path, PathKey, ScopeKey, Status, Health                     string
	Commit, ArtifactID, RollbackOf                              *string
	Snapshot, Compose                                           json.RawMessage
	Graph, VerifyAssignment, CheckPrevious                      bool
	ExpectedPrevious                                            *string
	Lease                                                       *struct{ TaskID, Owner string }
}

type Result struct {
	Applied  bool   `json:"applied"`
	Conflict string `json:"conflict,omitempty"`
}

type journal struct {
	ctx context.Context
	db  *store.Store
	tx  *sql.Tx
}

func Apply(ctx context.Context, db *store.Store, r Request) (Result, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()
	j := journal{ctx, db, tx}
	if r.Op == "finish" && !slices.Contains([]string{"SUCCESS", "FAILED", "PARTIAL_FAILED", "CANCELLED", "TIMED_OUT", "NEEDS_ATTENTION"}, r.Status) {
		return Result{}, errors.New("发布结束状态无效")
	}
	if (r.Op == "health" || r.Op == "finish") && !slices.Contains([]string{"HEALTHY", "FAILED", "UNKNOWN", "NOT_CHECKED"}, r.Health) {
		return Result{}, errors.New("发布健康状态无效")
	}
	if r.ID == "" {
		return Result{}, errors.New("发布记录 ID 无效")
	}
	if r.Op == "begin" && r.ArtifactID != nil {
		changed, err := j.update("UPDATE artifacts SET pinned_at=pinned_at WHERE id=@id AND lifecycle_state='ACTIVE' AND (pruned_at IS NULL OR storage_type='REGISTRY_IMAGE')", []string{"id"}, *r.ArtifactID)
		if err != nil {
			return Result{}, err
		}
		if !changed {
			return Result{Conflict: "构建产物不存在或归档已清理"}, nil
		}
	}
	if r.Lease != nil {
		held, err := j.holdLease(r)
		if err != nil || !held {
			return Result{}, err
		}
	}
	var result Result
	switch r.Op {
	case "begin":
		result, err = j.begin(r)
	case "activate", "finish":
		result.Applied, err = j.advance(r)
	case "health":
		result.Applied, err = j.update("UPDATE deployment_records SET health_status=@health,health_observed_at=@now WHERE id=@id AND status='SUCCESS'", []string{"health", "now", "id"}, r.Health, time.Now().UnixMilli(), r.ID)
	default:
		return Result{}, errors.New("未知发布记录操作")
	}
	if err != nil || !result.Applied {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return Result{}, err
	}
	return result, nil
}

func (j journal) update(query string, names []string, args ...any) (bool, error) {
	result, err := j.tx.ExecContext(j.ctx, j.db.Bind(query, names...), args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (j journal) holdLease(r Request) (bool, error) {
	status := "status='RUNNING'"
	if r.Op == "finish" {
		status = "status IN ('RUNNING','CANCEL_REQUESTED')"
	}
	var expires int64
	query := j.db.Bind(`UPDATE tasks SET updated_at=updated_at
WHERE id=@id AND lease_owner=@owner AND `+status+` AND lease_expires_at>=@now
RETURNING lease_expires_at`, "id", "owner", "now")
	err := j.tx.QueryRowContext(j.ctx, query, r.Lease.TaskID, r.Lease.Owner, time.Now().UnixMilli()).Scan(&expires)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return expires >= time.Now().UnixMilli(), err
}

const recent = " AND (activated_at IS NOT NULL OR status='SUCCESS') ORDER BY COALESCE(activated_at, started_at) DESC NULLS LAST,id DESC LIMIT 1"

func (j journal) begin(r Request) (Result, error) {
	if r.Lease != nil {
		var id string
		query := j.db.Bind(`SELECT t.id FROM task_targets t JOIN pipeline_runs p ON p.task_id=t.task_id
WHERE p.id=@run AND t.task_id=@task AND t.id=@target AND t.server_id=@host AND t.status='RUNNING'`, "run", "task", "target", "host")
		err := j.tx.QueryRowContext(j.ctx, query, r.RunID, r.Lease.TaskID, r.TargetID, r.ServerID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return Result{}, nil
		}
		if err != nil {
			return Result{}, err
		}
	}
	if r.Graph {
		var scope sql.NullString
		err := j.tx.QueryRowContext(j.ctx, j.db.Bind("SELECT release_scope_key FROM deployment_records WHERE server_id=@host AND release_path_key=@path"+recent, "host", "path"), r.ServerID, r.PathKey).Scan(&scope)
		if err == nil && (!scope.Valid || scope.String != r.ScopeKey) {
			return Result{Conflict: "部署目录已有其他发布，请先核查当前部署方式及归属"}, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Result{}, err
		}
		if r.VerifyAssignment {
			var assigned string
			err = j.tx.QueryRowContext(j.ctx, j.db.Bind("SELECT deploy_path FROM deployment_records WHERE service_id=@svc AND environment_id=@env AND server_id=@host AND deploy_path IS NOT NULL"+recent, "svc", "env", "host"), r.ServiceID, r.EnvironmentID, r.ServerID).Scan(&assigned)
			if err == nil && (slices.Contains(strings.Split(assigned, "/"), "..") || path.Clean(assigned) != r.PathKey) {
				return Result{Conflict: "该服务的发布位置已变化，请重新预览发布计划"}, nil
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return Result{}, err
			}
		}
	}
	var prev sql.NullString
	var status string
	err := j.tx.QueryRowContext(j.ctx, j.db.Bind("SELECT id, status FROM deployment_records WHERE release_scope_key=@scope"+recent, "scope"), r.ScopeKey).Scan(&prev, &status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Result{}, err
	}
	if prev.Valid && r.Graph && status != "SUCCESS" {
		return Result{Conflict: "当前发布状态待核查，暂不能覆盖"}, nil
	}
	if r.CheckPrevious && (prev.Valid != (r.ExpectedPrevious != nil) || r.ExpectedPrevious != nil && *r.ExpectedPrevious != prev.String) {
		return Result{Conflict: "当前版本已变化，请重新预览回滚"}, nil
	}
	names := []string{"id", "run", "target", "artifact", "svc", "env", "host", "version", "root", "pkey", "scope", "previous", "rollback", "snapshot", "at"}
	const insert = `INSERT INTO deployment_records(
  id,pipeline_run_id,task_target_id,artifact_id,service_id,environment_id,server_id,status,
  release_version,deploy_path,release_path_key,release_scope_key,health_status,previous_deployment_id,
  rollback_of_deployment_id,release_snapshot_json,started_at)
VALUES(@id,@run,@target,@artifact,@svc,@env,@host,'RUNNING',@version,@root,@pkey,@scope,
  'PENDING',@previous,@rollback,@snapshot,@at)`
	inserted, err := j.update(insert, names,
		r.ID, r.RunID, r.TargetID, r.ArtifactID, r.ServiceID, r.EnvironmentID, r.ServerID, r.Commit,
		r.Path, r.PathKey, r.ScopeKey, prev, r.RollbackOf, jsonText(r.Snapshot), time.Now().UnixMilli())
	return Result{Applied: inserted}, err
}

func jsonText(value json.RawMessage) any {
	if len(value) == 0 {
		return nil
	}
	return string(value)
}

func (j journal) advance(r Request) (bool, error) {
	var task *string
	if r.Lease != nil {
		task = &r.Lease.TaskID
	}
	// Bind the affected record to the parent task as well as holding its lease.
	where := " WHERE id=@id AND status='RUNNING' AND (CAST(@task AS TEXT) IS NULL OR task_target_id IN (SELECT id FROM task_targets WHERE task_id=@task))"
	now := time.Now().UnixMilli()
	if r.Op == "activate" {
		// A retried acknowledgement refers to the original activation. Preserve its time and evidence.
		return j.update(`UPDATE deployment_records SET activated_at=COALESCE(activated_at,@now),
compose_release_json=CASE WHEN activated_at IS NULL THEN COALESCE(@compose,compose_release_json) ELSE compose_release_json END`+where, []string{"now", "compose", "id", "task"}, now, jsonText(r.Compose), r.ID, task)
	}
	var observed *int64
	if r.Health != "NOT_CHECKED" {
		observed = &now
	}
	ok, err := j.update("UPDATE deployment_records SET status=@status,artifact_id=COALESCE(@artifact,artifact_id),health_status=@health,health_observed_at=@observed,finished_at=@now"+where, []string{"status", "artifact", "health", "observed", "now", "id", "task"}, r.Status, r.ArtifactID, r.Health, observed, now, r.ID, task)
	if err != nil || !ok || r.Status != "SUCCESS" {
		return ok, err
	}
	_, err = j.tx.ExecContext(j.ctx, j.db.Bind(`INSERT INTO service_runtime_discovery(service_id,server_id,revision,attempts,next_at,suppressed)
SELECT s.id,h.id,1,0,@now,0 FROM deployment_records d
JOIN pipeline_runs r ON r.id=d.pipeline_run_id JOIN services s ON s.id=d.service_id
JOIN projects p ON p.id=r.project_id AND p.id=s.project_id JOIN servers h ON h.id=d.server_id
WHERE d.id=@id AND s.archived_at IS NULL AND p.deleted_at IS NULL AND s.runtime_name IS NOT NULL AND h.is_active=1
ON CONFLICT(service_id,server_id) DO UPDATE SET revision=service_runtime_discovery.revision+1,
attempts=0,next_at=excluded.next_at,last_error=NULL WHERE service_runtime_discovery.suppressed=0`, "now", "id"), now, r.ID)
	return ok, err
}
