package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var Kinds = []string{"PROJECT", "SERVICE", "SERVER", "SERVER_GROUP", "NODE", "NODE_GROUP", "DOCKER_IMAGE", "ARTIFACT_DEFINITION", "ARTIFACT_VERSION", "REPOSITORY", "ENVIRONMENT_SET", "OPERATION_PLAN", "MONITOR"}
var runTag = regexp.MustCompile(`(?i):run-([0-9a-f]{8})-[0-9a-f-]{27}$`)
var digest = regexp.MustCompile(`(?i)(@sha256:[0-9a-f]{12})[0-9a-f]{52}$`)

// ImageLabel formats an image reference for display in search and task history.
func ImageLabel(ref, id string) string {
	if strings.HasPrefix(ref, "veyops-build/") {
		id = strings.TrimPrefix(id, "sha256:")
		if id != "" {
			return "构建镜像 " + id[:min(12, len(id))]
		}
		return "构建镜像"
	}
	if id, ok := strings.CutPrefix(ref, "sha256:"); ok {
		return id[:min(12, len(id))]
	}
	return digest.ReplaceAllString(runTag.ReplaceAllString(ref, ":run-$1"), "$1…")
}
func (s Reader) Search(ctx context.Context, term, kind string) (Row, error) {
	return s.SearchEnabled(ctx, term, kind, func(string) bool { return true })
}
func (s Reader) SearchEnabled(ctx context.Context, term, kind string, enabled func(string) bool) (Row, error) {
	term = strings.ToLower(strings.TrimSpace(term))
	if term == "" {
		return Row{"items": []Row{}, "hasMore": false}, nil
	}
	kinds := Kinds
	if kind != "" {
		if !slices.Contains(Kinds, kind) {
			return nil, fmt.Errorf("unknown search kind")
		}
		kinds = []string{kind}
	}
	parts := make([]string, 0, len(kinds))
	for _, k := range kinds {
		if !enabled(k) {
			continue
		}
		// The default result set has exactly one route for each object.
		// Existing server hits retain their dedicated tools. Explicit legacy
		// group searches still only return server-compatible groups.
		if k == "SERVER_GROUP" && kind == "" {
			continue
		}
		name := strings.ToLower(k)
		if k == "ARTIFACT_VERSION" && kind == "" {
			name = "artifact_all"
		}
		q := s.fragment(name)
		if k == "MONITOR" {
			q = strings.Replace(q, "{{monitors}}", MonitorView(true, enabled("SERVICE") && enabled("PROJECT")), 1)
		}
		if k == "NODE" && kind == "" && enabled("SERVER") {
			q += " and (r.type_id<>'server' or r.state='PAUSED')"
		}
		if !strings.Contains(term, ":") {
			q = strings.ReplaceAll(q, "r.image_repository || ':' || r.image_tag", "cast(null as text)")
		}
		parts = append(parts, q)
	}
	if len(parts) == 0 {
		return Row{"items": []Row{}, "hasMore": false}, nil
	}
	prefix := "with visible_projects as (select cast(null as text) as id,cast(null as text) as name,cast(null as text) as slug where 1=0), "
	if enabled("PROJECT") {
		prefix = `with visible_projects as (select p.id,p.name,p.slug from projects p where ` + visible + `), `
	}
	q := prefix + `hits as (` + strings.Join(parts, " union all ") + `) select kind,id,name,identifier,"projectId","projectName",image_context from hits order by priority,case when kind='ARTIFACT_VERSION' then 1 else 0 end,lower(name),kind,id limit 31`
	e := escaped(term)
	rows, err := s.query(ctx, s.Bind(q, "term", "prefix", "contains"), term, e+"%", "%"+e+"%")
	if err != nil {
		return nil, err
	}
	more := len(rows) > 30
	rows = rows[:min(len(rows), 30)]
	for _, r := range rows {
		raw := r["image_context"]
		delete(r, "image_context")
		if r["projectId"] == nil {
			delete(r, "projectId")
			delete(r, "projectName")
		}
		if raw != nil {
			var extra Row
			if err := json.Unmarshal([]byte(str(raw)), &extra); err != nil {
				return nil, err
			}
			r["name"] = ImageLabel(str(r["name"]), str(extra["imageId"]))
			for k, v := range extra {
				if v != nil && v != "" {
					r[k] = v
				}
			}
		}
	}
	return Row{"items": rows, "hasMore": more}, nil
}
