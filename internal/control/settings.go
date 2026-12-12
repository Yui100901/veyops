package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"unicode"
)

var settingKeys = []string{"defaultBuildLocation", "defaultMaxParallelTargets", "defaultOperationFailurePolicy", "defaultOperationTimeoutSeconds", "maxConcurrentFlowsPerServer", "targetWorkspaceRoot"}
var projectSettingKeys = []string{"defaultBuildLocation", "defaultMaxParallelTargets", "targetWorkspaceRoot"}
var defaults = object{"defaultBuildLocation": "TARGET", "defaultMaxParallelTargets": 10, "defaultOperationFailurePolicy": "CONTINUE", "defaultOperationTimeoutSeconds": 300, "maxConcurrentFlowsPerServer": 10, "targetWorkspaceRoot": "~/.veyops/workspace"}

const systemKey = "system:execution-defaults"

func (q *request) settings(key string) (object, error) {
	var raw string
	out := object{}
	e := q.row("select value_json from system_settings where key=?", key).Scan(&raw)
	if errors.Is(e, sql.ErrNoRows) {
		return out, nil
	}
	if e != nil {
		return nil, e
	}
	var persisted object
	if e = json.Unmarshal([]byte(raw), &persisted); e != nil {
		return nil, e
	}
	for _, k := range settingKeys {
		if v, ok := persisted[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}
func validSetting(k string, v any) bool {
	switch k {
	case "defaultBuildLocation":
		return v == "TARGET" || v == "MANAGER"
	case "defaultOperationFailurePolicy":
		return v == "CONTINUE" || v == "STOP"
	case "targetWorkspaceRoot":
		s, ok := v.(string)
		if !ok || !validText(s, 2, 512) || strings.ContainsFunc(s, unicode.IsControl) {
			return false
		}
		tail, found := strings.CutPrefix(s, "~/")
		if !found {
			tail, found = strings.CutPrefix(s, "/")
		}
		return found && !slices.ContainsFunc(strings.Split(tail, "/"), func(s string) bool { return s == "" || s == "." || s == ".." })
	}
	n, ok := v.(float64)
	limit := map[string]int{"defaultMaxParallelTargets": 100, "maxConcurrentFlowsPerServer": 10, "defaultOperationTimeoutSeconds": 3600}[k]
	return ok && n == math.Trunc(n) && n >= 1 && n <= float64(limit)
}
func (a *API) settingsRoutes(r chi.Router, version string) {
	a.route(r, "GET", "artifacts/builds", 200, signed, (*request).artifactBuilds)
	a.route(r, "GET", "artifacts/builds/{runId}/versions", 200, signed, (*request).artifactBuildVersions)
	a.route(r, "GET", "artifacts/{id}/download", 200, signed, (*request).downloadArtifact)
	a.direct(r, "POST", "artifact-retention/prune", 201, admin, (*request).pruneArtifacts)
	a.route(r, "GET", "artifact-retention/preview", 200, admin, readSnapshot(admin, (*request).archiveRetentionPreview))
	a.direct(r, "POST", "artifact-retention/preview", 201, admin, readSnapshot(admin, (*request).artifactCleanupPreview))
	a.route(r, "GET", "artifact-retention/policy", 200, admin, (*request).retentionPolicy)
	a.route(r, "PUT", "artifact-retention/policy", 200, admin, (*request).configureRetentionPolicy)
	a.route(r, "DELETE", "artifact-retention/policy", 200, admin, (*request).configureRetentionPolicy)
	a.route(r, "PUT", "artifact-retention/artifacts/{id}/pin", 200, admin, (*request).pinArtifact)
	for _, path := range []string{"system", "projects/{id}/execution-settings"} {
		a.route(r, "GET", path, 200, signed, func(q *request) (any, error) { return q.executionSettings(version, false) })
		a.route(r, "PATCH", path, 200, admin, func(q *request) (any, error) { return q.executionSettings(version, true) })
	}
}
func (q *request) executionSettings(version string, write bool) (any, error) {
	id := chi.URLParam(q.Request, "id")
	keys := settingKeys
	key := systemKey
	if id != "" {
		if _, e := uuid.Parse(id); e != nil {
			return nil, reject(400, "无效项目 ID")
		}
		var ok bool
		predicate := ""
		if write {
			predicate = " and deleted_at is null"
		}
		if e := q.row("select exists(select 1 from projects where id=?"+predicate+")", id).Scan(&ok); e != nil {
			return nil, e
		}
		if !ok {
			return nil, reject(404, "项目不存在或已归档")
		}
		key = "project:" + id + ":execution-defaults"
		keys = projectSettingKeys
	}
	if write {
		patch, e := q.body(keys...)
		if e != nil {
			return nil, e
		}
		if len(patch) > 0 {
			if e = q.lock(key); e != nil {
				return nil, e
			}
			cur, e := q.settings(key)
			if e != nil {
				return nil, e
			}
			for k, v := range patch {
				if v == nil && id != "" {
					delete(cur, k)
				} else if validSetting(k, v) {
					cur[k] = v
				} else {
					return nil, reject(400, "设置值无效")
				}
			}
			raw, _ := json.Marshal(cur)
			if _, e = q.exec("update system_settings set value_json=?,updated_at=? where key=?", string(raw), now(), key); e != nil {
				return nil, e
			}
			if id != "" {
				e = q.audit("project.settings.update", "project", id, patch)
			} else {
				e = q.audit("system.settings.update", "system-settings", key, patch)
			}
			if e != nil {
				return nil, e
			}
		}
	}
	system := maps.Clone(defaults)
	saved, e := q.settings(systemKey)
	if e != nil {
		return nil, e
	}
	maps.Copy(system, saved)
	if id != "" {
		over, e := q.settings(key)
		if e != nil {
			return nil, e
		}
		effective := maps.Clone(system)
		maps.Copy(effective, over)
		return object{"system": system, "effective": effective, "overrides": over}, nil
	}
	if write {
		return system, nil
	}
	system["version"] = version
	system["database"] = q.api.Database.Dialect
	system["workerEnabled"] = os.Getenv("WORKER_ENABLED") != "false"
	system["defaultAiPermission"] = "READ_ONLY"
	system["stage"] = "项目执行图、构建部署与可选 AI"
	features := object{}
	for _, k := range []string{"authentication", "credentials", "ssh", "commands", "operationPlans", "projects", "pipelines", "deployments", "ai", "backups"} {
		features[k] = true
	}
	system["features"] = features
	return system, nil
}
