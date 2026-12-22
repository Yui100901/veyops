package control

import (
	"encoding/json"
	"github.com/google/uuid"
	"regexp"
	"slices"
	"strconv"
)

type selector struct {
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"`
	Project string `json:"project,omitempty"`
	Service string `json:"service,omitempty"`
	Unit    string `json:"unit,omitempty"`
}
type location struct {
	ID       string   `json:"id,omitempty"`
	Server   string   `json:"serverId"`
	Type     string   `json:"type"`
	Selector selector `json:"selector"`
	Logs     bool     `json:"logsEnabled"`
	Monitor  bool     `json:"monitorEnabled"`
	Alerts   bool     `json:"alertsEnabled"`
}
type collection struct {
	Enabled   bool       `json:"enabled"`
	Mode      string     `json:"mode"`
	Servers   []string   `json:"serverIds"`
	Locations []location `json:"locations"`
}

func (c *collection) expand() {
	if c.Locations != nil {
		return
	}
	c.Locations = []location{}
	for _, s := range c.Servers {
		c.Locations = append(c.Locations, location{Server: s, Type: c.Mode, Selector: selector{Kind: "RUNTIME_NAME"}, Logs: c.Enabled, Monitor: c.Enabled, Alerts: c.Enabled})
	}
}

var containerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,162}$`)
var runtimeName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,246}$`)
var unitName = regexp.MustCompile(`^(?:[a-zA-Z0-9_.:@-]|\\x[0-9a-fA-F]{2})+\.service$`)

func (s selector) valid(kind, runtime string) bool {
	switch s.Kind {
	case "RUNTIME_NAME":
		return s == (selector{Kind: s.Kind}) && runtimeName.MatchString(runtime)
	case "CONTAINER_NAME":
		return kind == "DOCKER" && s == (selector{Kind: s.Kind, Name: s.Name}) && containerName.MatchString(s.Name)
	case "COMPOSE_SERVICE":
		return kind == "DOCKER" && s == (selector{Kind: s.Kind, Project: s.Project, Service: s.Service}) && containerName.MatchString(s.Service) && containerName.MatchString(s.Project)
	case "SYSTEMD_UNIT":
		return kind == "SYSTEMD" && s == (selector{Kind: s.Kind, Unit: s.Unit}) && len(s.Unit) <= 255 && unitName.MatchString(s.Unit)
	}
	return false
}
func parseLogCollection(raw any) (collection, error) {
	var c collection
	bad := reject(400, "请核对服务日志位置和匹配条件")
	source, ok := raw.(map[string]any)
	if !ok || json.Unmarshal([]byte(encode(raw)), &c) != nil {
		return c, bad
	}
	if v, ok := source["locations"]; ok {
		items, ok := v.([]any)
		if !ok {
			return c, bad
		}
		for _, r := range items {
			m, ok := r.(map[string]any)
			if !ok {
				return c, bad
			}
			for _, k := range []string{"logsEnabled", "monitorEnabled", "alertsEnabled"} {
				if _, ok := m[k].(bool); !ok {
					return c, bad
				}
			}
		}
	} else if c.Mode != "DOCKER" && c.Mode != "SYSTEMD" || c.Servers == nil || c.Enabled && len(c.Servers) == 0 {
		return c, bad
	}
	c.expand()
	if len(c.Locations) > 100 {
		return c, bad
	}
	return c, nil
}

func (q *request) syncLocations(project, service, name, runtime string, raw any) (collection, error) {
	c, err := parseLogCollection(raw)
	if err != nil {
		return c, err
	}
	var exists bool
	if err := q.row("select exists(select 1 from service_monitors where id=?)", service).Scan(&exists); err != nil {
		return c, err
	}
	if !exists && len(c.Locations) == 0 {
		return collection{Mode: "DOCKER", Servers: []string{}, Locations: []location{}}, nil
	}
	if _, e := q.exec("insert into service_monitors(id,name,service_id,project_id,runtime_name,revision) values(?,?,?,?,?,1) on conflict(id) do update set revision=service_monitors.revision+1", service, name, service, project, runtime); e != nil {
		return c, e
	}
	return q.replaceMonitorLocations(service, project, service, runtime, c)
}

func (q *request) replaceMonitorLocations(monitor string, project, service any, runtime string, c collection) (collection, error) {
	bad := reject(400, "请核对服务日志位置和匹配条件")
	out := collection{Mode: "DOCKER", Servers: []string{}, Locations: []location{}}
	previous, e := q.rows("select id,server_id,type,selector_json,enabled,monitor_enabled,removed_at from service_log_sources where monitor_id=?", monitor)
	if e != nil {
		return c, e
	}
	type identity struct{ server, kind, selector string }
	old := map[identity]object{}
	for _, r := range previous {
		old[identity{field(r, "server_id"), field(r, "type"), field(r, "selector_json")}] = r
	}
	seen := map[identity]bool{}
	t := now()
	for _, loc := range c.Locations {
		if loc.Type != "DOCKER" && loc.Type != "SYSTEMD" || !loc.Selector.valid(loc.Type, runtime) || loc.Alerts && !loc.Monitor {
			return c, bad
		}
		rows, e := q.rows("select is_active from servers where id=?", loc.Server)
		if e != nil {
			return c, e
		}
		if len(rows) == 0 || rows[0]["is_active"] != int64(1) && (loc.Logs || loc.Monitor) {
			return c, bad
		}
		key := identity{loc.Server, loc.Type, encode(loc.Selector)}
		if seen[key] {
			return c, reject(400, "同一服务器上的位置重复")
		}
		seen[key] = true
		prev := old[key]
		if !q.api.Plan.Has("logs") && loc.Logs && (prev == nil || prev["removed_at"] != nil || prev["enabled"] != int64(1)) {
			return c, reject(403, "尚未启用日志采集")
		}
		monitorChanged := prev == nil || (prev["monitor_enabled"] == int64(1)) != loc.Monitor
		if prev != nil {
			loc.ID = field(prev, "id")
			changes := ""
			if (prev["enabled"] == int64(1)) != loc.Logs {
				changes = ",next_at=" + strconv.FormatInt(t, 10) + ",lease=null,lease_until=0,error=null"
				if loc.Logs {
					changes += ",read_from=" + strconv.FormatInt(t, 10) + ",attempted_at=null,succeeded_at=null"
					if _, e = q.exec("delete from service_log_streams where source_id=?", loc.ID); e != nil {
						return c, e
					}
				}
			}
			_, e = q.exec("update service_log_sources set enabled=?,monitor_enabled=?,alerts_enabled=?,removed_at=null"+changes+" where id=?", flag(loc.Logs), flag(loc.Monitor), flag(loc.Alerts), loc.ID)
		} else {
			loc.ID = uuid.NewString()
			_, e = q.exec("insert into service_log_sources(id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,?,?,?,?,?,?,?,?,?,0)", loc.ID, monitor, project, service, loc.Server, loc.Type, key.selector, flag(loc.Logs), flag(loc.Monitor), flag(loc.Alerts), t-300000, t)
		}
		if e != nil {
			return c, e
		}
		if monitorChanged {
			if _, e = q.exec("delete from service_monitor_observations where location_id=?", loc.ID); e != nil {
				return c, e
			}
			if loc.Monitor {
				if _, e = q.exec("insert into service_monitor_observations(location_id,status,message,instances_json,config_key,next_at,lease_until) values(?,'PENDING','等待首次采样','[]','',?,0)", loc.ID, t); e != nil {
					return c, e
				}
			}
		}
		if loc.Monitor && service != nil {
			if _, e = q.exec("update service_runtime_discovery set suppressed=0 where service_id=? and server_id=? and suppressed=1", service, loc.Server); e != nil {
				return c, e
			}
		}
		if len(out.Locations) == 0 || loc.Logs && !out.Enabled {
			out.Mode = loc.Type
		}
		out.Enabled = out.Enabled || loc.Logs
		if !slices.Contains(out.Servers, loc.Server) {
			out.Servers = append(out.Servers, loc.Server)
		}
		out.Locations = append(out.Locations, loc)
	}
	for k, r := range old {
		if seen[k] || r["removed_at"] != nil {
			continue
		}
		if _, e = q.exec("update service_log_sources set enabled=0,monitor_enabled=0,alerts_enabled=0,lease=null,lease_until=0,removed_at=? where id=?", t, r["id"]); e != nil {
			return c, e
		}
		if _, e = q.exec("delete from service_monitor_observations where location_id=?", r["id"]); e != nil {
			return c, e
		}
	}
	return out, nil
}
