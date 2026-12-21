// Package runledger owns the durable admission and write receipts of native
// graph runs. Rows live alongside approval records in system_settings so a
// frozen pre-cutover database can be upgraded without rewriting its schema.
package runledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
type State struct {
	Revision   int64  `json:"revision"`
	ClaimOrder int64  `json:"claimOrder,omitempty"`
	Owner      string `json:"owner,omitempty"`
	LastRun    string `json:"lastRun,omitempty"`
	Order      int64  `json:"order,omitempty"`
	Source     string `json:"source,omitempty"`
	Applied    string `json:"applied,omitempty"`
	Verified   string `json:"verified,omitempty"`
	Unknown    bool   `json:"unknown,omitempty"`
}
type Baseline struct {
	Key      string `json:"key"`
	Revision int64  `json:"revision"`
	Applied  string `json:"applied,omitempty"`
	Verified string `json:"verified,omitempty"`
	LastRun  string `json:"lastRun,omitempty"`
}

func (s State) Baseline(key string) Baseline {
	return Baseline{key, s.Revision, s.Applied, s.Verified, s.LastRun}
}

type Fence struct {
	Baseline
	Order        int64    `json:"order"`
	Source       string   `json:"source,omitempty"`
	Ordered      bool     `json:"ordered,omitempty"`
	Automatic    bool     `json:"automatic,omitempty"`
	Verification string   `json:"verification,omitempty"`
	Writes       []string `json:"writes"`
	Approval     string   `json:"approval,omitempty"`
	Environment  string   `json:"environment,omitempty"`
	Reviewers    []string `json:"reviewers,omitempty"`
	Grant        string   `json:"grant,omitempty"`
	PlanHash     string   `json:"planHash,omitempty"`
	Digest       string   `json:"digest,omitempty"`
}

const TargetPrefix = "deployment-target:"

var ErrChanged = errors.New("部署基线已变化，请核对当前版本后重新申请")
var ErrUnknown = errors.New("上次部署结果未知，请管理员核对实际目标后解除阻塞")
var ErrBusy = errors.New("该目标已有发布进行中，请稍后重新预览")
var ErrOlder = errors.New("目标已有更晚提交的发布或回滚，已拒绝过期写入")
var ErrSource = errors.New("来源分支不可比较，请明确选择按提交顺序发布")
var ErrGrant = errors.New("发布授权或审批内容已变化，请重新申请")

func Hash(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func Read(ctx context.Context, db Reader, key string) (State, error) {
	var s State
	var raw string
	err := db.QueryRowContext(ctx, "select value_json from system_settings where key=$1", TargetPrefix+key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal([]byte(raw), &s) != nil || s.Revision < 0 || raw == "null" {
		return s, ErrUnknown
	}
	return s, nil
}
func lock(ctx context.Context, tx *sql.Tx, key string, now int64) (State, error) {
	// The same key is used by all entry points. No transaction spans two
	// remote operations. One run owns exactly one host in a multi-host batch.
	_, err := tx.ExecContext(ctx, `insert into system_settings(key,value_json,updated_at) values($1,'{}',$2)
 on conflict(key) do update set updated_at=system_settings.updated_at`, TargetPrefix+key, now)
	if err != nil {
		return State{}, err
	}
	return Read(ctx, tx, key)
}
func (s State) save(ctx context.Context, tx *sql.Tx, key string, now int64) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "update system_settings set value_json=$1,updated_at=$2 where key=$3", string(raw), now, TargetPrefix+key)
	return err
}

// Next allocates a project-local run order at submission, before any build
// can race its successors. Rollback of the transaction rolls it back too.
func Next(ctx context.Context, tx *sql.Tx, project string) (int64, error) {
	var n int64
	err := tx.QueryRowContext(ctx, `insert into system_settings(key,value_json,updated_at) values($1,'{}',1)
 on conflict(key) do update set updated_at=system_settings.updated_at+1 returning updated_at`, "graph-run-order:"+project).Scan(&n)
	return n, err
}
func (b Baseline) Check(s State) error {
	if s.Unknown {
		return ErrUnknown
	}
	if b.Key == "" || s.Baseline(b.Key) != b {
		return ErrChanged
	}
	if s.Owner != "" {
		return ErrBusy
	}
	return nil
}

// Reserve consumes the approval baseline in the same transaction as creation
// of the run. In particular, an approval cannot be resubmitted during FIFO wait.
func (f Fence) Reserve(ctx context.Context, tx *sql.Tx, run string, now int64) error {
	b := f.Baseline
	s, err := lock(ctx, tx, b.Key, now)
	if err != nil {
		return err
	}
	if err = b.Check(s); err != nil {
		return err
	}
	s.Owner = run
	s.ClaimOrder = f.Order
	s.Revision++
	return s.save(ctx, tx, b.Key, now)
}
func (f Fence) access(ctx context.Context, db Reader, run string) error {
	if f.Approval == "" {
		return nil
	}
	var raw string
	var record struct {
		Status, RunID, ConfigurationHash, EnvironmentID, RequesterID, ReviewerID string
		Baseline                                                                 *Baseline
	}
	err := db.QueryRowContext(ctx, "select value_json from system_settings where key=$1", "release-request:"+f.Approval).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrGrant
	}
	if err != nil {
		return err
	}
	if json.Unmarshal([]byte(raw), &record) != nil || record.Status != "EXECUTED" || record.RunID != run || record.ConfigurationHash != f.Digest || record.Baseline == nil || *record.Baseline != f.Baseline || record.EnvironmentID != f.Environment || len(f.Reviewers) != 2 || record.RequesterID != f.Reviewers[0] || record.ReviewerID != f.Reviewers[1] {
		return ErrGrant
	}
	var valid bool
	if err = db.QueryRowContext(ctx, `select exists(select 1 from execution_flow_runs r join execution_graphs g on g.id=r.graph_id
	join execution_graph_versions v on v.graph_id=g.id and v.version=g.published_version
	where r.id=$1 and r.version=g.published_version and r.created_by=$2 and v.retired_at is null and r.configuration_hash=$3)`, run, record.RequesterID, f.PlanHash).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return ErrGrant
	}
	hash, err := f.Authority(ctx, db)
	if err != nil {
		return err
	}
	if hash != f.Grant {
		return ErrGrant
	}
	return nil
}
func (f Fence) Authority(ctx context.Context, db Reader) (string, error) {
	values := []any{}
	keys := []string{"access:production:" + f.Environment, "access:environment:" + f.Environment}
	for _, user := range f.Reviewers {
		var role string
		var updated int64
		err := db.QueryRowContext(ctx, "select role,updated_at from users where id=$1 and status='ACTIVE' and role in ('ADMIN','OPERATOR') and must_change_password=0", user).Scan(&role, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrGrant
		}
		if err != nil {
			return "", err
		}
		values = append(values, user, role, updated)
		keys = append(keys, "access:user:"+user)
	}
	for _, key := range keys {
		var raw string
		err := db.QueryRowContext(ctx, "select value_json from system_settings where key=$1", key).Scan(&raw)
		if err != nil && (!strings.HasPrefix(key, "access:user:") || !errors.Is(err, sql.ErrNoRows)) {
			if errors.Is(err, sql.ErrNoRows) {
				return "", ErrGrant
			}
			return "", err
		}
		values = append(values, raw)
	}
	return Hash(values), nil
}
func (f Fence) Acquire(ctx context.Context, tx *sql.Tx, run string, now int64) error {
	s, err := lock(ctx, tx, f.Key, now)
	if err != nil {
		return err
	}
	if s.Unknown {
		return ErrUnknown
	}
	if f.Approval != "" {
		if s.Owner != run || s.Revision != f.Revision+1 {
			return ErrChanged
		}
		return f.access(ctx, tx, run)
	}
	if s.Owner == run {
		return nil
	}
	if s.Owner != "" {
		if f.Order < s.ClaimOrder {
			return ErrOlder
		}
		return ErrBusy
	}
	if f.Order <= s.Order {
		return ErrOlder
	}
	if f.Automatic && !f.Ordered && s.Source != "" && s.Source != f.Source {
		return ErrSource
	}
	s.Owner = run
	s.ClaimOrder = f.Order
	s.Revision++
	return s.save(ctx, tx, f.Key, now)
}

// CheckBoundary also covers legacy or initially unprotected commands if a
// production boundary was introduced while they were waiting for a slot.
func CheckBoundary(ctx context.Context, tx *sql.Tx, run string, f *Fence) error {
	if f != nil && f.Approval != "" {
		return f.CheckOwner(ctx, tx, run)
	}
	rows, err := tx.QueryContext(ctx, `select r.project_id,r.flow_id,r.execution_server_id,e.value_json
 from execution_flow_runs r cross join system_settings p
 left join system_settings e on e.key='access:environment:'||substr(p.key,19)
 where r.id=$1 and p.key like 'access:production:%'`, run)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var project, flow, server string
		var raw sql.NullString
		var env struct {
			ProjectID          string
			FlowIDs, ServerIDs []string
		}
		if err = rows.Scan(&project, &flow, &server, &raw); err != nil {
			return err
		}
		if !raw.Valid || json.Unmarshal([]byte(raw.String), &env) != nil || env.ProjectID == "" || slices.Contains(env.ServerIDs, server) || env.ProjectID == project && slices.Contains(env.FlowIDs, flow) {
			return ErrGrant
		}
	}
	return rows.Err()
}

func (f Fence) CheckOwner(ctx context.Context, db Reader, run string) error {
	s, err := Read(ctx, db, f.Key)
	if err != nil {
		return err
	}
	if s.Owner != run || s.Unknown || f.Approval != "" && s.Revision != f.Revision+1 {
		return ErrChanged
	}
	return f.access(ctx, db, run)
}

// Finish releases only our own claim. An ambiguous remote outcome is never
// made safe by elapsed time, a restart or another successful build.
func (f Fence) Finish(ctx context.Context, tx *sql.Tx, run string, now int64, wrote, unknown, verified bool) error {
	s, err := lock(ctx, tx, f.Key, now)
	if err != nil {
		return err
	}
	if s.Owner != run {
		return nil
	}
	s.Owner = ""
	s.ClaimOrder = 0
	s.LastRun = run
	if wrote || unknown {
		s.Order = max(s.Order, f.Order)
		s.Source = f.Source
		s.Unknown = unknown
		if unknown {
			s.Applied = ""
		} else {
			s.Applied = run
		}
		if verified && !unknown {
			s.Verified = run
		}
	}
	return s.save(ctx, tx, f.Key, now)
}
func Reconcile(ctx context.Context, tx *sql.Tx, key, run string, revision, now int64) error {
	s, err := lock(ctx, tx, key, now)
	if err != nil {
		return err
	}
	if !s.Unknown || s.Owner != "" || s.LastRun != run || s.Revision != revision {
		return ErrChanged
	}
	s.Revision++
	s.Unknown = false
	s.Applied = ""
	return s.save(ctx, tx, key, now)
}
