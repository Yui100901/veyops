package control

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
)

type selectedHosts struct {
	ServerIDs      []string `json:"serverIds"`
	GroupIDs       []string `json:"groupIds"`
	DeploymentIDs  []string `json:"deploymentTargetIds"`
	ProjectIDs     []string `json:"projectIds"`
	EnvironmentIDs []string `json:"environmentIds"`
	Tags           []string `json:"tags"`
	Saved          string   `json:"savedTargetId"`
	Source         string   `json:"sourceTaskId"`
}
type member struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Host string `json:"host"`
}

func distinct(v []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, id := range v {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
func (q *request) groupedIDs(ids []string, deployment, scoped bool) ([]string, error) {
	ids = distinct(ids)
	if len(ids) == 0 {
		return nil, nil
	}
	table, members, gid, order := "server_groups", "server_group_members", "group_id", "s.id"
	if scoped {
		order = "m.sort_order,m.created_at,m.server_id"
	}
	if deployment {
		table, members, gid, order = "deployment_targets", "deployment_target_servers", "target_id", "m.sort_order,m.server_id"
	}
	host := "s.id"
	join := " left join servers s on s.id=m.server_id and s.is_active=1"
	if deployment {
		host = "m.server_id"
		join = ""
	}
	rows, e := q.rows("select g.id,"+host+" as sid from "+table+" g left join "+members+" m on m."+gid+"=g.id"+join+" where g.id in("+q.listParam()+") order by "+order, encode(ids))
	if e != nil {
		return nil, e
	}
	by := map[string][]string{}
	for _, row := range rows {
		k := field(row, "id")
		if _, ok := by[k]; !ok {
			by[k] = nil
		}
		if sid := field(row, "sid"); sid != "" {
			by[k] = append(by[k], sid)
		}
	}
	var out []string
	for _, id := range ids {
		list, ok := by[id]
		if !ok || scoped && len(list) == 0 {
			return nil, reject(400, "所选分组或部署目标不存在或没有可用服务器")
		}
		out = append(out, list...)
	}
	return out, nil
}
func (q *request) matchingHosts(tags, includes, excludes []string) ([]string, error) {
	rows, e := q.rows("select id,tags_json from servers where is_active=1 order by id")
	if e != nil {
		return nil, e
	}
	var out []string
	for _, r := range rows {
		id := field(r, "id")
		if slices.Contains(excludes, id) {
			continue
		}
		var labels []string
		if e = json.Unmarshal([]byte(field(r, "tags_json")), &labels); e != nil {
			return nil, e
		}
		if slices.Contains(includes, id) || len(tags) > 0 && !slices.ContainsFunc(tags, func(t string) bool { return !slices.Contains(labels, t) }) {
			out = append(out, id)
		}
	}
	return out, nil
}
func (q *request) resolveSelection(s selectedHosts) ([]sshTarget, object, error) {
	var ids []string
	var rule object
	if s.Saved != "" {
		if len(s.ServerIDs)+len(s.GroupIDs)+len(s.ProjectIDs)+len(s.EnvironmentIDs)+len(s.DeploymentIDs)+len(s.Tags) > 0 {
			return nil, nil, reject(400, "常用目标不能与其他目标混用")
		}
		rs, e := q.rows("select * from saved_targets where id=?", s.Saved)
		if e != nil {
			return nil, nil, e
		}
		if len(rs) == 0 {
			return nil, nil, reject(404, "常用目标不存在")
		}
		rule = rs[0]
		var tags, inc, exc []string
		for k, p := range map[string]*[]string{"tags_json": &tags, "include_json": &inc, "exclude_json": &exc} {
			if e = json.Unmarshal([]byte(field(rule, k)), p); e != nil {
				return nil, nil, e
			}
		}
		ids, e = q.matchingHosts(tags, inc, exc)
		if e != nil {
			return nil, nil, e
		}
	} else {
		ids = append(ids, s.ServerIDs...)
		group, e := q.groupedIDs(s.GroupIDs, false, false)
		if e != nil {
			return nil, nil, e
		}
		ids = append(ids, group...)
		legacy := s.DeploymentIDs
		if len(s.ProjectIDs)+len(s.EnvironmentIDs) > 0 {
			for _, v := range []struct {
				sql string
				ids []string
			}{{"select count(*) from projects p where p.deleted_at is null and p.id in(", s.ProjectIDs}, {"select count(*) from environments e join projects p on p.id=e.project_id where p.deleted_at is null and e.id in(", s.EnvironmentIDs}} {
				if len(v.ids) == 0 {
					continue
				}
				var n int
				if e = q.row(v.sql+q.listParam()+")", encode(v.ids)).Scan(&n); e != nil {
					return nil, nil, e
				}
				if n != len(distinct(v.ids)) {
					return nil, nil, reject(400, "所选项目或环境不存在")
				}
			}
			rows, e := q.rows("select distinct c.target_id,c.target_selection_json from service_environment_configs c join environments e on e.id=c.environment_id join projects p on p.id=e.project_id where p.deleted_at is null and (p.id in("+q.listParam()+") or e.id in("+q.listParam()+")) order by c.target_id", encode(append([]string{}, s.ProjectIDs...)), encode(append([]string{}, s.EnvironmentIDs...)))
			if e != nil {
				return nil, nil, e
			}
			for _, r := range rows {
				if data := field(r, "target_selection_json"); data != "" {
					var selection selectedHosts
					if e = json.Unmarshal([]byte(data), &selection); e != nil {
						return nil, nil, e
					}
					ids = append(ids, selection.ServerIDs...)
					gs, e := q.groupedIDs(selection.GroupIDs, false, true)
					if e != nil {
						return nil, nil, e
					}
					ids = append(ids, gs...)
				} else if id := field(r, "target_id"); id != "" {
					legacy = append(legacy, id)
				}
			}
		}
		extra, e := q.groupedIDs(legacy, true, false)
		if e != nil {
			return nil, nil, e
		}
		ids = append(ids, extra...)
		if len(s.Tags) > 0 {
			extra, e = q.matchingHosts(s.Tags, nil, nil)
			if e != nil {
				return nil, nil, e
			}
			ids = append(ids, extra...)
		}
		if len(ids) == 0 {
			return nil, nil, reject(400, "请明确选择至少一台服务器")
		}
	}
	targets, e := q.sshTargets(distinct(ids))
	return targets, rule, e
}

// Preserve JSON.stringify ordering/escaping so a Go preview can be confirmed by Nest.
var jsSeparators = regexp.MustCompile(`(\\+)u202([89])`)

func jsJSON(input any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(input)
	s := jsSeparators.ReplaceAllStringFunc(strings.TrimSuffix(b.String(), "\n"), func(m string) string {
		n := len(m) - 5
		if n%2 == 0 {
			return m
		}
		sep := "\u2028"
		if strings.HasSuffix(m, "9") {
			sep = "\u2029"
		}
		return m[:n-1] + sep
	})
	return s
}
func selectionHash(input any) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(jsJSON(input))))
}

var targetKeys = []string{"serverIds", "groupIds", "projectIds", "environmentIds", "deploymentTargetIds", "savedTargetId", "tags", "sourceTaskId"}

func previewCommandTargets(q *request) (any, error) {
	o, e := q.body(targetKeys...)
	if e != nil {
		return nil, e
	}
	s, e := parseTargetSelection(o)
	if e != nil {
		return nil, e
	}
	if e := q.graphLock(); e != nil {
		return nil, e
	}
	targets, rule, e := q.resolveCommandSelection(s)
	if e != nil {
		return nil, e
	}
	if e = q.checkOperationTargets(targets); e != nil {
		return nil, e
	}
	return targetPreview(targets, rule)
}
func parseTargetSelection(o object) (selectedHosts, error) {
	var s selectedHosts
	if json.Unmarshal([]byte(encode(o)), &s) != nil {
		return s, reject(400, "目标参数无效")
	}
	for _, v := range [][]string{s.ServerIDs, s.GroupIDs, s.ProjectIDs, s.EnvironmentIDs, s.DeploymentIDs} {
		if len(v) > 100 {
			return s, reject(400, "选择超过单次上限")
		}
	}
	if len(s.Tags) > 30 {
		return s, reject(400, "标签过多")
	}
	for _, id := range []string{s.Source, s.Saved} {
		if id != "" {
			if _, err := uuid.Parse(id); err != nil {
				return s, reject(400, "目标编号无效")
			}
		}
	}
	return s, nil
}
func (q *request) resolveCommandSelection(s selectedHosts) ([]sshTarget, object, error) {

	var src object
	if s.Source != "" {
		rs, e := q.rows("select created_by,task_type,payload_json from tasks where id=? and deleted_at is null", s.Source)
		if e != nil {
			return nil, nil, e
		}
		if len(rs) == 0 {
			return nil, nil, reject(404, "任务不存在")
		}
		src = rs[0]
		if q.user.Role != "ADMIN" && q.user.ID != src["created_by"] {
			return nil, nil, reject(403, "只能从自己提交的任务选择目标")
		}
		if !slices.Contains([]string{"COMMAND", "OPERATION_PLAN"}, field(src, "task_type")) || len(s.ServerIDs) == 0 || len(s.GroupIDs)+len(s.Tags)+len(s.ProjectIDs)+len(s.EnvironmentIDs)+len(s.DeploymentIDs) > 0 || s.Saved != "" {
			return nil, nil, reject(400, "请选择原任务中的具体服务器")
		}
	}
	targets, rule, e := q.resolveSelection(s)
	if e != nil {
		return nil, nil, e
	}
	if src != nil {
		rows, e := q.rows("select server_id from task_targets where task_id=? and status in ('FAILED','NEEDS_ATTENTION','TIMED_OUT','CANCELLED')", s.Source)
		if e != nil {
			return nil, nil, e
		}
		eligible := map[string]bool{}
		for _, r := range rows {
			eligible[field(r, "server_id")] = true
		}
		var original struct{ Targets []sshTarget }
		if e = json.Unmarshal([]byte(field(src, "payload_json")), &original); e != nil {
			return nil, nil, e
		}
		old := map[string]sshTarget{}
		for _, t := range original.Targets {
			old[t.ID] = t
		}
		for _, t := range targets {
			prev, ok := old[t.ID]
			if !eligible[t.ID] || !ok {
				return nil, nil, reject(400, "所选服务器不在原任务异常目标中")
			}
			if prev.Host != t.Host || prev.Port != t.Port || prev.Username != t.Username || prev.Fingerprint != t.Fingerprint || prev.CredentialID != t.CredentialID || prev.Nonce != t.Nonce {
				return nil, nil, reject(409, "原任务 SSH 配置已变化")
			}
		}
	}
	return targets, rule, nil
}
func targetPreview(targets []sshTarget, rule object) (object, error) {
	members := make([]member, 0, len(targets))
	for _, t := range targets {
		members = append(members, member{t.ID, t.Name, t.Host})
	}
	out := object{"count": len(targets), "targets": members}
	var hashInput any = targets
	if rule != nil {
		hashInput = []any{rule["id"], rule["tags_json"], rule["include_json"], rule["exclude_json"], targets}
		var prev []member
		added, removed := []member{}, []member{}
		if raw := field(rule, "confirmed_json"); raw != "" {
			if e := json.Unmarshal([]byte(raw), &prev); e != nil {
				return nil, e
			}
			before, after := map[string]bool{}, map[string]bool{}
			for _, m := range prev {
				before[m.ID] = true
			}
			for _, m := range members {
				after[m.ID] = true
				if !before[m.ID] {
					added = append(added, m)
				}
			}
			for _, m := range prev {
				if !after[m.ID] {
					removed = append(removed, m)
				}
			}
		}
		out["savedTarget"] = object{"id": rule["id"], "name": rule["name"], "confirmedAt": rule["confirmed_at"], "added": added, "removed": removed}
	}
	out["targetHash"] = selectionHash(hashInput)
	return out, nil
}
