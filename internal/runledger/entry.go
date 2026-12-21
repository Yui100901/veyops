package runledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

const entryPrefix = "entry-group:"
const holdPrefix = "entry-wait:"
const ReplacementPrefix = "entry-replaced:"

type Entry struct {
	SourceOrder int64  `json:"sourceOrder"`
	Group       string `json:"group"`
	Submission  string `json:"submission"`
	Number      int64  `json:"number"`
	Mode        string `json:"mode"`
	Scope       string `json:"scope"`
	WaitFor     string `json:"waitFor,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type Replacement struct {
	By     string `json:"by"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// A group is scoped to a published entry, optionally narrowed to a ref or
// a target. A multi-target submission never replaces its own siblings.
func (s *Entry) Enqueue(ctx context.Context, tx *sql.Tx, run string, now int64, late bool) (map[string]Replacement, error) {
	group, err := json.Marshal(s.Group)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `insert into system_settings(key,value_json,updated_at) values($1,$2,$3)`, entryPrefix+run, string(group), s.Number); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `select r.id from system_settings g join execution_flow_runs r on g.key='entry-group:'||r.id
 where g.value_json=$1 and g.updated_at<$2 and r.deleted_at is null and r.status in ('QUEUED','WAITING','RUNNING','CANCEL_REQUESTED')
 order by g.updated_at`, string(group), s.Number)
	if err != nil {
		return nil, err
	}
	var previous []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		previous = append(previous, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	changed := map[string]Replacement{}
	for _, id := range previous {
		if s.WaitFor == "" {
			s.WaitFor = id
			s.Reason = "等待同一入口的在先运行结束"
		}
		if late || s.Mode == "FIFO" {
			break
		}
		// The runner locks this same row before admission or dispatch. Never
		// cancel from a snapshot that predates its latest side effects.
		var status, raw string
		var admitted sql.NullInt64
		err = tx.QueryRowContext(ctx, `update execution_flow_runs set status=status where id=$1 and status in ('QUEUED','WAITING','RUNNING') and deleted_at is null returning status,execution_admitted_at,inputs_json`, id).Scan(&status, &admitted, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var prev struct {
			EntrySchedule   *Entry
			DeploymentFence *Fence
		}
		if json.Unmarshal([]byte(raw), &prev) != nil || prev.EntrySchedule == nil || prev.EntrySchedule.Group != s.Group || prev.EntrySchedule.Submission == s.Submission || prev.EntrySchedule.SourceOrder > s.SourceOrder {
			continue
		}
		queued := status == "QUEUED" && !admitted.Valid
		if !queued && s.Mode != "CANCEL_SAFE" {
			continue
		}
		if prev.DeploymentFence != nil && prev.DeploymentFence.Approval != "" {
			s.Reason = "已批准发布不可被替代，等待发布结束"
			continue
		}
		change := Replacement{By: run, Status: "REPLACED", Reason: "由同一入口的新提交替代"}
		if !queued {
			safe, err := interruptible(ctx, tx, id)
			if err != nil {
				return nil, err
			}
			if !safe {
				s.Reason = "在先运行已进入发布、审批或不可安全中断的步骤，继续等待"
				continue
			}
			change.Status, change.Reason = "CANCEL_REQUESTED", "新提交请求取消在先构建，等待工作进程确认退出"
		}
		if _, err = tx.ExecContext(ctx, "update execution_flow_runs set status='CANCEL_REQUESTED' where id=$1", id); err != nil {
			return nil, err
		}
		outcome, err := json.Marshal(change)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "insert into system_settings(key,value_json,updated_at) values($1,$2,$3)", ReplacementPrefix+id, string(outcome), now); err != nil {
			return nil, err
		}
		changed[id] = change
	}
	if s.WaitFor != "" {
		if _, err = tx.ExecContext(ctx, "insert into system_settings(key,value_json,updated_at) values($1,$2,$3)", holdPrefix+run, string(group), now); err != nil {
			return nil, err
		}
	}
	return changed, nil
}
func interruptible(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `select node_type,status,child_run_id is not null,dispatch_json is not null from execution_node_runs where run_id=$1`, id)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	seen := false
	for rows.Next() {
		var kind, status string
		var child, dispatch bool
		if err = rows.Scan(&kind, &status, &child, &dispatch); err != nil {
			return false, err
		}
		seen = true
		if child || dispatch {
			return false, nil
		}
		if status == "PENDING" || status == "SKIPPED" {
			continue
		}
		if !slices.Contains([]string{"START", "CHECKOUT", "BUILD", "LOG", "DELAY", "CONDITION", "SWITCH", "PARALLEL", "JOIN"}, kind) {
			return false, nil
		}
	}
	return seen, rows.Err()
}

// Ready releases the FIFO hold independently from the host limit. The
// latter must still be evaluated under the normal server lock.
func (s *Entry) Ready(ctx context.Context, tx *sql.Tx, run string) (bool, error) {
	var waiting bool
	group, err := json.Marshal(s.Group)
	if err != nil {
		return false, err
	}
	err = tx.QueryRowContext(ctx, `select exists(select 1 from system_settings g join execution_flow_runs r on g.key='entry-group:'||r.id
 where g.value_json=$1 and g.updated_at<$2 and r.deleted_at is null and r.status in ('QUEUED','WAITING','RUNNING','CANCEL_REQUESTED'))`, string(group), s.Number).Scan(&waiting)
	if err != nil || waiting {
		return false, err
	}
	_, err = tx.ExecContext(ctx, "delete from system_settings where key=$1", holdPrefix+run)
	return err == nil, err
}
func (s *Entry) Done(ctx context.Context, tx *sql.Tx, run string) error {
	_, err := tx.ExecContext(ctx, "delete from system_settings where key in ($1,$2)", holdPrefix+run, entryPrefix+run)
	return err
}
