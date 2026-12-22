package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

type credentialEdge struct{ id, name string }
type consumers struct {
	history, detail bool
	entries         map[string]map[string]object
	edges           map[string][]credentialEdge
	sets            map[string]string
}

func (u *consumers) edge(kind, id, cred, label string) {
	if _, ok := u.entries[cred]; ok {
		key := kind + "/" + id
		u.edges[key] = append(u.edges[key], credentialEdge{cred, label})
	}
}
func usageRow(key, group, name, state, impact, href string) object {
	return object{"key": key, "group": group, "name": name, "state": state, "impact": impact, "href": href}
}
func (u *consumers) add(cred string, row object, path string) {
	m := u.entries[cred]
	if m == nil || u.history != (row["state"] == "HISTORY" || row["state"] == "DISABLED") {
		return
	}
	key := field(row, "key")
	if m[key] == nil {
		row = withSource(row)
		row["paths"] = []string{}
		m[key] = row
	}
	if u.detail {
		paths := m[key]["paths"].([]string)
		if !slices.Contains(paths, path) {
			m[key]["paths"] = append(paths, path)
		}
	}
}

func (a *API) credentialConsumers(r chi.Router) {
	a.route(r, "GET", "credentials/usage-summary", 200, signed, credentialUses)
	a.route(r, "GET", "credentials/{id}/usage", 200, signed, credentialUses)
	a.route(r, "DELETE", "credentials/{id}", 200, admin, func(q *request) (any, error) { return q.removeReferenced("CREDENTIAL", chi.URLParam(q.Request, "id")) })
}
func credentialUses(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	page := 1
	history := false
	if id != "" {
		if _, e := uuid.Parse(id); e != nil {
			return nil, reject(400, "凭据编号无效")
		}
		if raw := q.URL.Query().Get("page"); raw != "" {
			var e error
			page, e = strconv.Atoi(raw)
			if e != nil || page < 1 || page > 100000 {
				return nil, reject(400, "分页无效")
			}
		}
		history = q.URL.Query().Get("history") == "true"
	}
	u := consumers{history: history, detail: id != "", entries: map[string]map[string]object{}, edges: map[string][]credentialEdge{}, sets: map[string]string{}}
	query := "select id from credentials where type<>'ENVIRONMENT_VARIABLE'"
	var args []any
	if id != "" {
		query += " and id=?"
		args = append(args, id)
	}
	rows, e := q.rows(query, args...)
	if e != nil {
		return nil, e
	}
	if id != "" && len(rows) == 0 {
		return nil, reject(404, "凭据不可见")
	}
	for _, row := range rows {
		u.entries[field(row, "id")] = map[string]object{}
	}
	if e = u.direct(q); e != nil {
		return nil, e
	}
	if q.user.Role != "VIEWER" {
		if e = u.projects(q); e != nil {
			return nil, e
		}
	}
	if q.user.Role == "ADMIN" {
		if e = u.extra(q, id); e != nil {
			return nil, e
		}
	}
	if id == "" {
		summary := map[string]int{}
		for cid, items := range u.entries {
			summary[cid] = len(items)
		}
		return summary, nil
	}
	all := []object{}
	for _, entry := range u.entries[id] {
		all = append(all, entry)
	}
	coll := collate.New(language.English)
	slices.SortFunc(all, func(a, b object) int {
		if d := coll.CompareString(field(a, "group"), field(b, "group")); d != 0 {
			return d
		}
		return coll.CompareString(field(a, "key"), field(b, "key"))
	})
	rows = all[min((page-1)*25, len(all)):min(page*25, len(all))]
	checks := object{}
	if q.user.Role == "ADMIN" {
		keys := []string{}
		for _, row := range rows {
			if row["canVerify"] == true {
				keys = append(keys, field(row, "key"))
			}
		}
		if len(keys) > 0 {
			stored, e := q.rows("select consumer,stamp,status,checked_at from credential_usage_checks where credential_id=? and consumer in("+q.listParam()+")", id, encode(keys))
			if e != nil {
				return nil, e
			}
			for _, v := range stored {
				k := field(v, "consumer")
				kind, target, _ := strings.Cut(k, "/")
				b, e := q.checkBinding(id, kind, target)
				if e != nil {
					var p *problem
					if errors.As(e, &p) {
						continue
					}
					return nil, e
				}
				if v["stamp"] == b.stamp {
					checks[k] = object{"status": v["status"], "checkedAt": v["checked_at"]}
				}
			}
		}
	}
	return object{"total": len(all), "items": rows, "checks": checks}, nil
}
func (u *consumers) direct(q *request) error {
	admin := q.user.Role == "ADMIN"
	hosts, e := q.rows("select s.id,s.name,s.credential_id,s.is_active,s.automatic_execution_credential_nonce,c.status,c.nonce from servers s left join credentials c on c.id=s.credential_id")
	if e != nil {
		return e
	}
	for _, h := range hosts {
		id, cid, name := field(h, "id"), field(h, "credential_id"), field(h, "name")
		active := h["is_active"] == int64(1)
		if !active && !admin {
			continue
		}
		state, impact := "HISTORY", "仅历史"
		if active {
			state, impact = "CONFIGURED", "轮换后需验证 SSH"
			u.edge("SERVER", id, cid, name)
			if h["automatic_execution_credential_nonce"] != nil {
				impact = "自动执行授权已失效，请重新授权"
				if h["status"] == "ACTIVE" && h["automatic_execution_credential_nonce"] == h["nonce"] {
					impact = "轮换后需重新授权自动执行"
				}
			}
		}
		r := usageRow("server/"+id, "服务器", name, state, impact, "#/servers?serverId="+id)
		r["canVerify"] = active && admin
		u.add(cid, r, "SSH 登录")
	}
	if q.user.Role == "VIEWER" {
		return nil
	}
	repos, e := q.rows("select r.id,r.name,r.project_id,r.credential_id,r.archived_at,p.name as project,p.deleted_at from repositories r join projects p on p.id=r.project_id where p.id<>?", systemProject)
	if e != nil {
		return e
	}
	for _, r := range repos {
		id, cid, name := field(r, "id"), field(r, "credential_id"), field(r, "name")
		archived := r["archived_at"] != nil || r["deleted_at"] != nil
		if archived && !admin {
			continue
		}
		state, impact := "CONFIGURED", "同一 ID，需验证仓库访问"
		if archived {
			state, impact = "HISTORY", "仅历史"
		} else {
			u.edge("REPOSITORY", id, cid, name)
		}
		entry := usageRow("repo/"+id, "项目仓库", field(r, "project")+" / "+name, state, impact, "#/projects/"+field(r, "project_id")+"/repositories?repositoryId="+id)
		entry["canVerify"] = !archived && admin
		u.add(cid, entry, "Git 认证")
	}
	regs, e := q.rows("select id,name,credential_id from registries")
	if e != nil {
		return e
	}
	for _, r := range regs {
		id, cid, name := field(r, "id"), field(r, "credential_id"), field(r, "name")
		u.edge("REGISTRY", id, cid, name)
		entry := usageRow("registry/"+id, "镜像仓库", name, "CONFIGURED", "同一 ID，需验证仓库访问", "#/images/registries")
		entry["canVerify"] = admin
		u.add(cid, entry, "镜像仓库认证")
	}
	if !admin {
		return nil
	}
	sources, e := q.rows("select id,name,credential_id,enabled from git_sources where credential_id is not null")
	if e != nil {
		return e
	}
	for _, s := range sources {
		impact := "轮换后须刷新仓库摘要"
		if s["enabled"] == int64(0) {
			impact = "来源已停用，仍绑定凭据"
		}
		u.add(field(s, "credential_id"), usageRow("git-source/"+field(s, "id"), "Git 来源", field(s, "name"), "CONFIGURED", impact, "#/settings/git-sources"), "发现仓库摘要")
	}
	vars, e := q.rows("select id,environment_set_id,credential_id,key from project_environment_set_variables where credential_id is not null")
	if e != nil {
		return e
	}
	for _, v := range vars {
		set := field(v, "environment_set_id")
		u.sets[field(v, "id")] = set
		u.edge("ENVIRONMENT_SET", set, field(v, "credential_id"), "变量集合 / "+field(v, "key"))
	}
	return nil
}

var usageKind = map[string]string{"GRAPH": "执行入口", "TRIGGER": "自动触发器", "RUN": "执行流运行", "TASK": "任务", "VARIABLE": "变量", "REPOSITORY": "项目仓库", "SERVICE_REPOSITORY": "服务仓库", "SERVICE_ENVIRONMENT": "服务配置"}

func graphHref(pid string, r object) string {
	pane := "published"
	if r["state"] == "DRAFT" {
		pane = "draft"
	}
	href := "#/projects/" + pid + "/execution-graph?pane=" + pane
	for _, pair := range [][2]string{{"flowId", "flow"}, {"version", "version"}, {"nodeId", "node"}} {
		if v := r[pair[0]]; v != nil {
			href += "&" + pair[1] + "=" + url.QueryEscape(fmt.Sprint(v))
		}
	}
	return href
}
func (u *consumers) projects(q *request) error {
	admin := q.user.Role == "ADMIN"
	mode := "current"
	if u.history {
		if !admin {
			return nil
		}
		mode = "history"
	}
	sql := "select id,name,deleted_at from projects where id<>?"
	if !u.history {
		sql += " and deleted_at is null"
	}
	ps, e := q.rows(sql, systemProject)
	if e != nil {
		return e
	}
	for _, p := range ps {
		pid := field(p, "id")
		refs, e := q.projectRefs(referenceScope{pid, mode, p["deleted_at"] != nil, 100})
		if e != nil {
			return e
		}
		for _, r := range refs {
			kind, typ, st, rid := field(r, "sourceKind"), field(r, "resourceType"), field(r, "state"), field(r, "resourceId")
			if kind == "SERVICE_PROTECTION" || kind == "REPOSITORY" || !admin && (kind != "GRAPH" || !slices.Contains([]string{"SERVER", "REPOSITORY", "REGISTRY"}, typ)) {
				continue
			}
			var edges []credentialEdge
			if typ == "CREDENTIAL" {
				edges = []credentialEdge{{rid, "凭据绑定"}}
			} else if st != "PENDING" && st != "HISTORY" {
				edges = u.edges[typ+"/"+rid]
			}
			key := strings.Join([]string{kind, field(r, "sourceId"), fmt.Sprint(firstValue(r["flowId"], r["nodeId"], "")), st}, "/")
			href := graphHref(pid, r)
			if r["taskId"] != nil {
				key = "task/" + field(r, "taskId")
			}
			switch {
			case u.sets[field(r, "sourceId")] != "":
				href = "#/projects/" + pid + "/environment-sets?environmentSetId=" + u.sets[field(r, "sourceId")]
			case r["serviceId"] != nil && slices.Contains([]string{"SERVICE_REPOSITORY", "SERVICE_ENVIRONMENT", "VARIABLE"}, kind):
				href = "#/projects/" + pid + "/services?serviceId=" + field(r, "serviceId")
			case r["taskId"] != nil:
				href = "#/tasks/" + field(r, "taskId")
			case r["runId"] != nil:
				href = "#/tasks/flows/" + pid + "/" + field(r, "runId")
			case kind == "VARIABLE":
				href = "#/projects/" + pid + "/configuration"
			}
			group := usageKind[kind]
			if group == "" {
				group = "项目资源"
			}
			label := fmt.Sprint(firstValue(r["flowName"], r["label"], r["nodeName"], group))
			if r["version"] != nil {
				label += " · v" + fmt.Sprint(r["version"])
			}
			impact := "继续引用同一 ID"
			if st == "HISTORY" {
				impact = "仅历史"
			} else if r["viaGroupId"] != nil || r["viaTargetId"] != nil {
				impact = "动态成员，可能影响"
			} else if kind == "TRIGGER" {
				impact = "轮换后核对授权"
			}
			for _, e := range edges {
				path := []string{e.name}
				for _, k := range []string{"viaGroupName", "viaTargetName", "nodeName", "fieldId"} {
					if v := field(r, k); v != "" {
						path = append(path, v)
					}
				}
				u.add(e.id, usageRow(key, group, field(p, "name")+" / "+label, st, impact, href), strings.Join(path, " → "))
			}
		}
	}
	return nil
}

func (u *consumers) extra(q *request, credential string) error {
	gateways, err := q.rows("select id,name,credential_id,status from node_gateways")
	if err != nil {
		return err
	}
	for _, g := range gateways {
		impact := "轮换后请验证网关，未执行的确认将失效"
		if g["status"] != "ACTIVE" {
			impact = "网关已停用，仍绑定凭据"
		}
		u.add(field(g, "credential_id"), usageRow("gateway/"+field(g, "id"), "受管网关", field(g, "name"), "CONFIGURED", impact, "#/nodes?tab=gateways"), "HTTPS 下发")
	}
	endpoints, err := q.rows("select id,name,credential_id,protocol from node_endpoints where credential_id is not null")
	if err != nil {
		return err
	}
	for _, r := range endpoints {
		id := field(r, "id")
		u.add(field(r, "credential_id"), usageRow("endpoint/"+id, "设备接入", field(r, "name"), "CONFIGURED", "轮换将中断连接并使未执行的确认失效", "#/nodes?tab=connectors"), field(r, "protocol"))
	}
	devices, err := q.rows("select n.id,n.name,r.credential_id,r.field_key from node_credential_refs r join nodes n on n.id=r.node_id")
	if err != nil {
		return err
	}
	for _, d := range devices {
		id := field(d, "id")
		u.add(field(d, "credential_id"), usageRow("node/"+id, "节点", field(d, "name"), "CONFIGURED", "轮换后请核对设备配置", "#/nodes?nodeId="+id), field(d, "field_key"))
	}
	if u.history {
		rows, e := q.rows("select v.id,v.version,v.credential_paths_json,g.project_id,p.name from execution_graph_versions v join execution_graphs g on g.id=v.graph_id join projects p on p.id=g.project_id where v.credential_paths_json is not null and p.id<>?", systemProject)
		if e != nil {
			return e
		}
		for _, r := range rows {
			var paths []object
			if e = json.Unmarshal([]byte(field(r, "credential_paths_json")), &paths); e != nil {
				return e
			}
			for _, p := range paths {
				key := "GRAPH/" + field(r, "id") + "/" + fmt.Sprint(firstValue(p["flowId"], p["nodeId"], "")) + "/HISTORY"
				href := "#/projects/" + field(r, "project_id") + "/execution-graph?pane=published&version=" + fmt.Sprint(r["version"])
				if f := field(p, "flowId"); f != "" {
					href += "&flow=" + url.QueryEscape(f)
				}
				u.add(field(p, "credentialId"), usageRow(key, "执行入口", field(r, "name")+" / "+fmt.Sprint(firstValue(p["flowName"], "执行图"))+" · v"+fmt.Sprint(r["version"]), "HISTORY", "仅历史 · 版本停用时的配置", href), field(p, "path"))
			}
		}
	}
	cfgs, e := q.rows("select c.config_json,c.project_id,c.service_id,s.name as service,p.name as project,p.deleted_at,s.archived_at from service_protection_configs c join services s on s.id=c.service_id join projects p on p.id=c.project_id")
	if e != nil {
		return e
	}
	for _, r := range cfgs {
		cfg, e := parseObject(r["config_json"])
		if e != nil {
			return e
		}
		st, impact := "CONFIGURED", "轮换后重新核对数据保护授权"
		if r["deleted_at"] != nil || r["archived_at"] != nil {
			st, impact = "HISTORY", "仅历史"
		}
		svc := field(r, "service_id")
		entry := usageRow("protection/"+svc, "备份与验证", field(r, "project")+" / "+field(r, "service"), st, impact, "#/projects/"+field(r, "project_id")+"/services?serviceId="+svc+"&panel=data-protection")
		for _, p := range [][2]string{{"source", "业务源库"}, {"validation", "验证库"}} {
			u.add(field(obj(cfg[p[0]]), "credentialId"), entry, p[1]+" · 数据库认证")
		}
		for _, p := range [][2]string{{"source", "源机"}, {"storage", "存储机"}, {"validation", "验证机"}} {
			t := obj(at(cfg, p[0], "target"))
			u.add(field(t, "credentialId"), entry, p[1]+" · SSH · "+field(t, "name"))
		}
	}
	sch, e := q.rows("select id,name,status,approved_targets_json from operation_schedules where status<>'DELETED'")
	if e != nil {
		return e
	}
	for _, r := range sch {
		active := r["status"] == "ENABLED"
		if u.history == active {
			continue
		}
		d, e := parseObject(r["approved_targets_json"])
		if e != nil {
			return e
		}
		st, impact := "RUNNABLE", "原确认范围，轮换后需重新预览"
		if !active {
			st, impact = "DISABLED", "已暂停 · 按现有主机绑定列出重新启用时的可能影响"
		}
		for _, id := range items(d["ids"]) {
			for _, h := range u.edges["SERVER/"+identity(id)] {
				u.add(h.id, usageRow("schedule/"+field(r, "id"), "自动作业", field(r, "name"), st, impact, "#/operations/schedules"), h.name)
			}
		}
	}
	op, st, impact := "not in", "PENDING", "执行已固定凭据版本，需核查"
	if u.history {
		op, st, impact = "in", "HISTORY", "仅历史"
	}
	sql := "select x.credential_id_snapshot,x.server_name_snapshot,t.id,t.name from task_targets x join tasks t on t.id=x.task_id where x.credential_id_snapshot is not null and t.deleted_at is null and t.status " + op + "(" + finishedTasks + ")"
	var args []any
	if credential != "" {
		sql += " and x.credential_id_snapshot=?"
		args = append(args, credential)
	}
	sql += " order by t.created_at desc,t.id,x.id"
	if u.history {
		sql += " limit 500"
	}
	rows, e := q.rows(sql, args...)
	if e != nil {
		return e
	}
	for _, r := range rows {
		id := field(r, "id")
		u.add(field(r, "credential_id_snapshot"), usageRow("task/"+id, "任务快照", field(r, "name"), st, impact, "#/tasks/"+id), field(r, "server_name_snapshot"))
	}
	return nil
}
