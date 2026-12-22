package control

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const runRetentionKey = "system:run-retention"
const prunedTaskLog = "task-log-pruned:"
const retentionBatch = 50

type retentionRule struct {
	Mode            string `json:"mode"`
	Value           int    `json:"value,omitempty"`
	IncludeFailures bool   `json:"includeFailures,omitempty"`
}
type retentionPair struct {
	History retentionRule `json:"history"`
	Logs    retentionRule `json:"logs"`
}
type retentionSettings struct {
	Automatic bool                     `json:"automatic"`
	Defaults  retentionPair            `json:"defaults"`
	Projects  map[string]retentionPair `json:"projects"`
}
type retentionConfig struct {
	Revision string            `json:"revision"`
	Settings retentionSettings `json:"settings"`
}

func (r retentionRule) valid(override bool) bool {
	switch r.Mode {
	case "INHERIT", "DISABLED":
		return (r.Mode == "DISABLED" || override) && r.Value == 0 && !r.IncludeFailures
	case "DAYS":
		return r.Value >= 1 && r.Value <= 3650
	case "LAST":
		return r.Value >= 1 && r.Value <= 10000
	}
	return false
}
func (p retentionSettings) valid() bool {
	if p.Projects == nil || !p.Defaults.History.valid(false) || !p.Defaults.Logs.valid(false) {
		return false
	}
	for id, pair := range p.Projects {
		if !catalogRunID.MatchString(id) || id == systemProject || !pair.History.valid(true) || !pair.Logs.valid(true) {
			return false
		}
	}
	return true
}
func (p retentionSettings) effective(id string) retentionPair {
	v := p.Defaults
	if r, ok := p.Projects[id]; ok {
		if r.History.Mode != "INHERIT" {
			v.History = r.History
		}
		if r.Logs.Mode != "INHERIT" {
			v.Logs = r.Logs
		}
	}
	return v
}
func (r retentionRule) due(finish, now int64, position int, failed bool) bool {
	if finish <= 0 || finish > now || failed && !r.IncludeFailures {
		return false
	}
	return r.Mode == "DAYS" && finish <= now-int64(r.Value)*(24*time.Hour).Milliseconds() || r.Mode == "LAST" && position > r.Value
}

func (q *request) retentionSettings() (retentionConfig, error) {
	var p retentionConfig
	var raw string
	err := q.row("select value_json from system_settings where key=?", runRetentionKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		p.Settings.Projects = map[string]retentionPair{}
		p.Settings.Defaults.History.Mode = "DISABLED"
		p.Settings.Defaults.Logs.Mode = "DISABLED"
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if json.Unmarshal([]byte(raw), &p) != nil || p.Revision == "" || !p.Settings.valid() {
		return p, reject(409, "运行保留策略无效，请核对配置")
	}
	return p, nil
}

func (a *API) runRetentionRoutes(r chi.Router) {
	a.route(r, "GET", "run-retention", 200, admin, readSnapshot(admin, func(q *request) (any, error) {
		cfg, err := q.retentionSettings()
		if err != nil {
			return nil, err
		}
		projects, err := q.rows("select id,name from projects where deleted_at is null and id<>? order by name,id", systemProject)
		return object{"revision": cfg.Revision, "settings": cfg.Settings, "projects": projects, "standalone": a.SharedGraph == nil}, err
	}))
	a.direct(r, "POST", "run-retention/preview", 200, admin, readSnapshot(admin, (*request).editRunRetention))
	a.route(r, "PUT", "run-retention", 200, admin, (*request).editRunRetention)
	a.route(r, "POST", "run-retention/execute", 200, admin, (*request).editRunRetention)
}

func (q *request) editRunRetention() (any, error) {
	preview := strings.HasSuffix(q.URL.Path, "/preview")
	execute := strings.HasSuffix(q.URL.Path, "/execute")
	if q.api.SharedGraph != nil {
		return nil, reject(409, "运行保留策略仅支持独立 Go 控制面")
	}
	b, err := q.body("settings", "revision", "previewHash")
	if err != nil {
		return nil, err
	}
	if !preview {
		if err = q.graphLock(); err != nil {
			return nil, err
		}
	}
	current, err := q.retentionSettings()
	if err != nil {
		return nil, err
	}
	if b["revision"] != current.Revision {
		return nil, reject(409, "保留策略已变化，请刷新")
	}
	draft := current.Settings
	if execute {
		if b["settings"] != nil {
			return nil, reject(400, "只能执行已保存的保留策略")
		}
	} else {
		draft = retentionSettings{}
		decoder := json.NewDecoder(bytes.NewBufferString(encode(b["settings"])))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&draft) != nil || !draft.valid() || at(b, "settings", "automatic") == nil {
			return nil, reject(400, "请核对保留方式、天数、次数和失败记录范围")
		}
		for id, p := range draft.Projects {
			if current.Settings.Projects[id] == p {
				continue
			}
			var exists bool
			if err = q.row("select exists(select 1 from projects where id=? and deleted_at is null)", id).Scan(&exists); err != nil {
				return nil, err
			}
			if !exists {
				return nil, reject(409, "项目已变化，请刷新")
			}
		}
	}
	stamp := now()
	plan, err := q.retentionPlan(draft, stamp)
	if err != nil {
		return nil, err
	}
	if preview {
		return plan.preview(), nil
	}
	if b["previewHash"] != plan.Hash {
		return nil, reject(409, "保留策略、到期范围或引用已变化，请重新预览")
	}
	if execute {
		return q.applyRetention(plan, stamp, "")
	}
	next := retentionConfig{Revision: uuid.NewString(), Settings: draft}
	if err = q.storeResourceRecord(runRetentionKey, next); err != nil {
		return nil, err
	}
	return next, q.audit("run-retention.update", "system", runRetentionKey, object{"revision": next.Revision, "settings": draft})
}

// Owner fencing and the dependency lock serialize automatic cleanup with
// manual confirmation. Advance past failed file operations between sweeps.
func (a *API) RunRetentionSweep(owner failureOwner) func(context.Context, int64) error {
	after := ""
	return func(ctx context.Context, at int64) error {
		q := a.recoveryRequest(ctx)
		cfg, err := q.retentionSettings()
		if err != nil || !cfg.Settings.Automatic || a.SharedGraph != nil {
			return err
		}
		var next string
		_, err = q.jobTransaction(func() (any, error) {
			if err := owner(ctx, q.tx); err != nil {
				return nil, err
			}
			if err := q.graphLock(); err != nil {
				return nil, err
			}
			cfg, err := q.retentionSettings()
			if err != nil || !cfg.Settings.Automatic {
				return nil, err
			}
			plan, err := q.retentionPlan(cfg.Settings, at)
			if err != nil {
				return nil, err
			}
			out, err := q.applyRetention(plan, at, after)
			next = field(out, "cursor")
			return out, err
		})
		if err == nil {
			after = next
		}
		return err
	}
}
