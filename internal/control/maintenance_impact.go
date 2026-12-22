package control

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/Yui100901/veyops/internal/schedule"
	"github.com/google/uuid"
)

type impactWindow struct{ start, end int64 }

func (w impactWindow) first(t schedule.Timing, anchor int64, next any) (int64, error) {
	n, ok := next.(int64)
	if !ok || n >= w.end {
		return 0, nil
	}
	if n >= w.start {
		return n, nil
	}
	n, err := t.Next(anchor, w.start-1)
	if n >= w.end {
		n = 0
	}
	return n, err
}

type impactEvidence struct {
	Server string `json:"serverId"`
	Source string `json:"source"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
	Href   string `json:"href"`
	At     int64  `json:"at,omitempty"`
}
type impactService struct {
	Name      string   `json:"name"`
	Positions []object `json:"positions"`
}

func (q *request) maintenanceImpact() (any, error) {
	b, err := q.body("serverIds", "startsAt", "endsAt")
	if err != nil {
		return nil, err
	}
	at := now()
	begin, bok := epochMillis(b["startsAt"])
	end, eok := epochMillis(b["endsAt"])
	ids := items(b["serverIds"])
	selected := map[string]bool{}
	if len(ids) < 1 || len(ids) > 250 || !bok || !eok || begin >= end || end <= at {
		return nil, reject(400, "请选择 1 至 250 台服务器及有效的预计时间段")
	}
	for _, v := range ids {
		id, _ := v.(string)
		if _, e := uuid.Parse(id); e != nil || len(id) != 36 || selected[id] {
			return nil, reject(400, "服务器清单无效")
		}
		selected[id] = true
	}
	hosts := encode(ids)
	servers, err := q.rows("select id,name from servers where is_active=1 and id in ("+q.listParam()+") order by name,id", hosts)
	if err != nil {
		return nil, err
	}
	if len(servers) != len(ids) {
		return nil, reject(400, "所选服务器已变化，请刷新")
	}
	services, err := q.impactServices(hosts, selected, at)
	if err != nil {
		return nil, err
	}
	evidence, err := q.hostEvidence(hosts)
	if err != nil {
		return nil, err
	}
	timed, err := q.plannedEvidence(impactWindow{begin, end}, selected)
	if err != nil {
		return nil, err
	}
	seen := map[impactEvidence]bool{}
	result := []impactEvidence{}
	for _, row := range append(evidence, timed...) {
		if !seen[row] {
			result = append(result, row)
			seen[row] = true
		}
	}
	return object{"generatedAt": at, "startsAt": begin, "endsAt": end, "servers": servers, "services": services, "evidence": result}, nil
}

func (q *request) impactServices(hosts string, selected map[string]bool, at int64) ([]*impactService, error) {
	rows, err := q.rows(`with positions as (
 select l.id,l.server_id,h.name as host,h.is_active,l.monitor_enabled,m.id as monitor,
 coalesce(m.service_label,m.name) as name, coalesce(m.service_id,m.id) as service_key, o.checked_at,o.status
 from service_log_sources l join `+q.monitorView()+` m on m.id=l.monitor_id join servers h on h.id=l.server_id

 left join service_monitor_observations o on o.location_id=l.id
 where l.removed_at is null)
 select * from positions where service_key in (select service_key from positions where server_id in (`+q.listParam()+`))
 order by name,service_key,host,id`, hosts)
	if err != nil {
		return nil, err
	}
	services := []*impactService{}
	byKey := map[string]*impactService{}
	for _, r := range rows {
		key := field(r, "service_key")
		s := byKey[key]
		if s == nil {
			s = &impactService{Name: field(r, "name")}
			byKey[key] = s
			services = append(services, s)
		}
		health, reason := "未知", "尚无有效采样"
		if r["checked_at"] != nil {
			reason = "最近采样已过期"
		}
		if r["is_active"] != int64(1) || r["monitor_enabled"] != int64(1) {
			reason = "主机或位置已停用"
		}
		if checked, ok := r["checked_at"].(int64); ok && checked <= at && checked >= at-90_000 && r["is_active"] == int64(1) && r["monitor_enabled"] == int64(1) {
			switch field(r, "status") {
			case "RUNNING":
				health, reason = "健康", ""
			case "STOPPED", "FAILED", "RESTARTING", "MISSING":
				health, reason = "异常", ""
			case "UNREACHABLE":
				reason = "无法连接服务器"
			case "UNKNOWN":
				reason = "无法读取运行状态"
			}
		}
		s.Positions = append(s.Positions, object{"serverId": r["server_id"], "host": r["host"], "affected": selected[field(r, "server_id")], "health": health, "unavailableReason": nullText(reason), "checkedAt": r["checked_at"], "href": "#/service-management/" + field(r, "monitor") + "?locationId=" + field(r, "id")})
	}
	return services, nil
}

func (q *request) hostEvidence(hosts string) ([]impactEvidence, error) {
	queries := []string{
		`select x.server_id,'任务目标快照' as source,t.name, case when x.status='RUNNING' then '正在运行' else '目标已确定，等待执行' end as detail,'#/tasks/'||t.id as href
 from task_targets x join tasks t on t.id=x.task_id where t.deleted_at is null and t.status in ('PENDING','RUNNING','CANCEL_REQUESTED') and x.status in ('PENDING','RUNNING') and x.server_id in (` + q.listParam() + `) order by x.server_id,t.id`}
	if q.monitorProjects() {
		queries = append(queries, `select a.server_id,'周期地址探测' as source,s.name||' / '||l.name as name,'该主机是探测来源，下线期间可能缺少观测' as detail,
 p.id as project_id,s.id as service_id,l.id as probe_id
 from address_probes a join service_addresses l on l.id=a.address_id join services s on s.id=l.service_id join projects p on p.id=s.project_id
 where a.enabled=1 and s.archived_at is null and p.deleted_at is null and a.server_id in (`+q.listParam()+`) order by a.server_id,l.id`,
			`with active as (select d.server_id,p.name as project,s.name as service,r.task_id,
 row_number() over(partition by d.service_id,d.server_id,coalesce(d.release_scope_key,d.environment_id)
 order by coalesce(d.activated_at,d.started_at,r.created_at) desc,r.created_at desc,d.id desc) as priority
 from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id left join task_targets x on x.id=d.task_target_id
 join services s on s.id=d.service_id join projects p on p.id=s.project_id
 where d.server_id in (`+q.listParam()+`) and (d.activated_at is not null or (x.release_scope_key is null and d.status='SUCCESS'))
 and s.archived_at is null and p.deleted_at is null)
 select server_id,'部署记录' as source,project||' / '||service as name,'在此主机有已生效的部署记录，实时状态以监控位置为准' as detail,'#/tasks/'||task_id as href from active where priority=1 order by server_id,project,service,task_id`)
	}
	var out []impactEvidence
	for _, sql := range queries {
		rows, err := q.rows(sql, hosts)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			href := field(r, "href")
			if probe := field(r, "probe_id"); probe != "" {
				href = "#/projects/" + field(r, "project_id") + "/services?serviceId=" + url.QueryEscape(field(r, "service_id")) + "&probe=" + url.QueryEscape(probe)
			}
			out = append(out, impactEvidence{field(r, "server_id"), field(r, "source"), field(r, "name"), field(r, "detail"), href, 0})
		}
	}
	return out, nil
}

func (q *request) plannedEvidence(w impactWindow, selected map[string]bool) ([]impactEvidence, error) {
	var out []impactEvidence
	var backups, jobs []object
	var err error
	if q.monitorProjects() {
		backups, err = q.rows(`select s.id,p.id as project,s.name,c.config_json,c.next_at from service_protection_configs c join services s on s.id=c.service_id join projects p on p.id=s.project_id where s.archived_at is null and p.deleted_at is null order by s.id`)
		if err != nil {
			return nil, err
		}
	}
	for _, r := range backups {
		cfg, e := parseObject(r["config_json"])
		if e != nil {
			return nil, e
		}
		var due int64
		if cron := field(cfg, "cron"); cron != "" {
			due, e = w.first(schedule.Timing{Type: "CRON", Cron: cron, TimeZone: field(cfg, "timeZone")}, 0, r["next_at"])
			if e != nil {
				return nil, e
			}
		}
		for _, role := range []struct{ key, name string }{{"source", "业务备份源机"}, {"storage", "备份存储机"}, {"validation", "备份验证机"}} {
			id := field(obj(obj(cfg[role.key])["target"]), "id")
			if !selected[id] {
				continue
			}
			detail, when := role.name+"，备份操作可能受影响", due
			if role.key == "validation" {
				detail = role.name + "，验证操作可能受影响"
				when = 0
			} else if due != 0 {
				detail = role.name + "，窗口内计划备份可能中断"
			}
			out = append(out, impactEvidence{id, "服务数据保护", field(r, "name"), detail, "#/projects/" + field(r, "project") + "/services?serviceId=" + field(r, "id") + "&panel=data-protection", when})
		}
	}
	if q.api.Plan.Has("operations") {
		jobs, err = q.rows("select id,name,config_json,approved_targets_json,next_run_at from operation_schedules where status='ENABLED' order by id")
		if err != nil {
			return nil, err
		}
	}
	for _, r := range jobs {
		var targets struct{ IDs []string }
		var cfg struct {
			Timing   schedule.Timing
			AnchorAt int64
		}
		if err = json.Unmarshal([]byte(field(r, "approved_targets_json")), &targets); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(field(r, "config_json")), &cfg); err != nil {
			return nil, err
		}
		for _, id := range targets.IDs {
			if selected[id] {
				due, e := w.first(cfg.Timing, cfg.AnchorAt, r["next_run_at"])
				if e != nil {
					return nil, e
				}
				if due != 0 {
					out = append(out, impactEvidence{id, "定时作业", field(r, "name"), "按已确认目标推算，列出窗口内首次计划", "#/operations/schedules", due})
				}
			}
		}
	}
	if !q.api.Plan.Has("flows") {
		return out, nil
	}
	rules, err := q.rows("select id,name,kind,config_json,next_at from " + activeGraphRules)
	if err != nil {
		return nil, err
	}
	byID := map[string]object{}
	for _, r := range rules {
		byID[field(r, "id")] = r
	}
	projects, err := q.rows("select id,name from projects where deleted_at is null and id<>? order by id", systemProject)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		project := field(p, "id")
		refs, e := q.projectRefs(referenceScope{project: project, mode: "runnable"})
		if e != nil {
			return nil, e
		}
		for _, ref := range refs {
			host := field(ref, "resourceId")
			if ref["resourceType"] != "SERVER" || !selected[host] {
				continue
			}
			source, detail, name := "可运行入口", "手动入口可能使用该主机", field(ref, "flowName")
			if name == "" {
				name = field(ref, "label")
			}
			if name == "" {
				name = "执行流"
			}
			candidate := ref["viaGroupId"] != nil || ref["viaTargetId"] != nil
			if candidate {
				detail = "动态候选目标，实际选机待运行确认"
			}
			var due int64
			if ref["sourceKind"] == "TRIGGER" {
				rule := byID[field(ref, "sourceId")]
				if rule == nil {
					continue
				}
				source, name = "执行流触发器", field(rule, "name")
				detail = field(rule, "kind") + " 可能触发，实际时间和执行目标待确认"
				if rule["kind"] == "CRON" {
					cfg, e := parseObject(rule["config_json"])
					if e != nil {
						return nil, e
					}
					due, e = w.first(schedule.Timing{Type: "CRON", Cron: field(cfg, "cron"), TimeZone: field(cfg, "timeZone")}, 0, rule["next_at"])
					if e != nil {
						return nil, e
					}
					if due == 0 {
						continue
					}
					detail = "窗口内首次计划触发"
					if cfg["cronMode"] == "POLL" {
						detail = "窗口内首次轮询，仓库变更才触发"
					}
					if candidate {
						detail += "，仅候选目标"
					}
				}
			}
			out = append(out, impactEvidence{host, source, field(p, "name") + " / " + name, detail, fmt.Sprintf("#/projects/%s/execution-graph?pane=published&version=%v&flow=%s", project, ref["version"], url.QueryEscape(field(ref, "flowId"))), due})
		}
	}
	return out, nil
}
