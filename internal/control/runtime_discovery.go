package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/google/uuid"
)

// A Docker-only target may have no systemd at all. Only return a complete
// empty list when we can distinguish that case from a failed SSH/CLI read.
const inventoryUnits = `export LC_ALL=C SYSTEMD_COLORS=0
if ! command -v systemctl >/dev/null 2>&1 && [ ! -d /run/systemd/system ] &&
   IFS= read -r init </proc/1/comm && [ -n "$init" ] && [ "$init" != systemd ]; then
  echo VEYOPS_UNIT_FILES
else
  systemctl list-units --type=service --full --all --plain --no-legend --no-pager &&
  echo VEYOPS_UNIT_FILES &&
  systemctl list-unit-files --type=service --full --no-legend --no-pager
fi`

func listedUnits(output string) ([]dockerinventory.Instance, bool) {
	files := false
	seen := map[string]bool{}
	rows := []dockerinventory.Instance{}
	for line := range strings.SplitSeq(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 1 && fields[0] == "VEYOPS_UNIT_FILES" {
			files = true
			continue
		}
		if len(fields) < 2 || !unitName.MatchString(fields[0]) || strings.HasSuffix(fields[0], "@.service") || strings.HasPrefix(fields[0], "-") || fields[1] == "alias" || fields[1] == "not-found" || seen[fields[0]] {
			continue
		}
		seen[fields[0]] = true
		unit := dockerinventory.Instance{Type: "SYSTEMD", Name: fields[0], ID: fields[0], Detail: fields[1], Status: "STOPPED", Associations: []map[string]any{}}
		if !files {
			unit.Status = "UNKNOWN"
			unit.Detail = strings.Join(fields[2:min(4, len(fields))], " / ")
			active, sub := "", ""
			if len(fields) > 2 {
				active = fields[2]
			}
			if len(fields) > 3 {
				sub = fields[3]
			}
			unit.Active = slices.Contains([]string{"active", "activating", "reloading", "refreshing"}, active)
			switch {
			case active == "failed" || fields[1] == "error":
				unit.Status = "FAILED"
			case strings.HasPrefix(sub, "auto-restart"):
				unit.Status = "RESTARTING"
			case active == "active" || active == "reloading":
				unit.Status = "RUNNING"
			case active == "inactive" || active == "deactivating":
				unit.Status = "STOPPED"
			}
		}
		rows = append(rows, unit)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows, files
}
func readSystemdInventory(client *transport.SSHClient) ([]dockerinventory.Instance, bool) {
	s, e := client.NewSession()
	if e != nil {
		return nil, false
	}
	defer s.Close()
	var out snapshotBuffer
	s.Stdout = &out
	s.Stderr = io.Discard
	if e = s.Run(inventoryUnits); e != nil {
		return nil, false
	}
	return listedUnits(out.buf.String())
}
func (q *request) probeDiscovered(t sshTarget) (rows []dockerinventory.Instance, complete bool) {
	ctx, cancel := context.WithTimeout(q.Context(), 35*time.Second)
	defer cancel()
	release, e := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if e != nil {
		return
	}
	defer release()
	e = q.withDockerSSH(ctx, t, func(client *transport.SSHClient) error {
		// Both inventories run independently. A slow Engine must not consume systemd's window.
		type result struct {
			rows []dockerinventory.Instance
			ok   bool
		}
		docker := make(chan result, 1)
		go func() {
			r, e := dockerinventory.Open(t.Socket, dockerendpoint.Dial(client.DialContext))
			if e != nil {
				docker <- result{}
				return
			}
			defer r.Close()
			dctx, stop := context.WithTimeout(ctx, 16*time.Second)
			defer stop()
			v, e := r.Containers(dctx)
			docker <- result{v, e == nil}
		}()
		var units []dockerinventory.Instance
		valid := false
		units, valid = readSystemdInventory(client)
		d := <-docker
		if d.ok {
			rows = d.rows
		}
		if valid {
			rows = append(rows, units...)
		}
		complete = d.ok && valid
		return nil
	})
	return rows, complete && e == nil
}
func (a *API) DiscoverRuntimes(ctx context.Context, at int64) error {
	req, e := http.NewRequestWithContext(ctx, "GET", "/", nil)
	if e != nil {
		return e
	}
	q := &request{Request: req, api: a}
	jobs, e := q.rows("select d.service_id,d.server_id,d.revision,d.attempts from service_runtime_discovery d join services s on s.id=d.service_id join projects p on p.id=s.project_id join servers h on h.id=d.server_id where s.archived_at is null and p.deleted_at is null and h.is_active=1 and d.suppressed=0 and d.next_at<=? order by d.next_at,d.service_id,d.server_id limit 4", at)
	if e != nil {
		return e
	}
	results := make(chan error, len(jobs))
	for _, j := range jobs {
		go func() { worker := *q; results <- worker.discoverOne(j, at) }()
	}
	var errs []error
	for range jobs {
		errs = append(errs, <-results)
	}
	return errors.Join(errs...)
}
func (q *request) discoverOne(j object, at int64) error {
	service, host := field(j, "service_id"), field(j, "server_id")
	rev := j["revision"].(int64)
	res, e := q.exec("update service_runtime_discovery set revision=revision+1,next_at=? where service_id=? and server_id=? and revision=? and next_at<=? and suppressed=0", at+60000, service, host, rev, at)
	if e != nil {
		return e
	}
	if n, e := res.RowsAffected(); e != nil || n == 0 {
		return e
	}
	targets, e := q.sshTargets([]string{host})
	var t sshTarget
	var items []dockerinventory.Instance
	complete := false
	if e == nil {
		t = targets[0]
		items, complete = q.probeDiscovered(t)
	}
	return q.finishDiscovery(j, t, items, complete)
}
func (q *request) finishDiscovery(j object, t sshTarget, items []dockerinventory.Instance, complete bool) error {
	service, host := field(j, "service_id"), field(j, "server_id")
	rev := j["revision"].(int64) + 1
	attempt := j["attempts"].(int64)
	delays := []int64{15000, 60000, 300000, 900000, 3600000}
	var next any
	if attempt >= 0 && attempt < int64(len(delays)) {
		next = now() + delays[attempt]
	}
	_, e := q.jobTransaction(func() (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		message := "未在部署服务器发现匹配的服务"
		if !complete {
			message = "运行清单读取不完整，请检查服务器与运行时权限"
		}
		r, e := q.exec("update service_runtime_discovery set attempts=?,next_at=?,last_error=? where service_id=? and server_id=? and revision=? and suppressed=0 and next_at>?", attempt+1, next, message, service, host, rev, now())
		if e != nil {
			return nil, e
		}
		if n, e := r.RowsAffected(); e != nil || n != 1 {
			return nil, e
		}
		if len(items) == 0 || t.ID == "" {
			return nil, nil
		}
		ts, e := q.sshTargets([]string{host})
		if e != nil {
			var p *problem
			if errors.As(e, &p) {
				return nil, nil
			}
			return nil, e
		}
		if dockerEndpoint(ts[0]) != dockerEndpoint(t) {
			return nil, nil
		}
		var project, name, runtime string
		e = q.row("select p.id,s.name,s.runtime_name from services s join projects p on p.id=s.project_id where s.id=? and s.archived_at is null and p.deleted_at is null and s.runtime_name is not null", service).Scan(&project, &name, &runtime)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, nil
		}
		if e != nil {
			return nil, e
		}
		releases, e := q.rows("select distinct d.environment_id,d.compose_release_json from deployment_records d join pipeline_runs r on r.id=d.pipeline_run_id where d.service_id=? and d.server_id=? and d.status='SUCCESS' and (d.compose_release_json is not null or r.artifact_type_snapshot='DOCKER_IMAGE')", service, host)
		if e != nil {
			return nil, e
		}
		projects := map[string]bool{}
		for _, v := range releases {
			var c struct{ ComposeProject string }
			if raw := field(v, "compose_release_json"); raw != "" {
				if e = json.Unmarshal([]byte(raw), &c); e != nil {
					return nil, e
				}
			}
			env := field(v, "environment_id")
			if c.ComposeProject == "" && len(service) >= 8 && len(env) >= 8 {
				c.ComposeProject = "veyops-" + service[:8] + "-" + env[:8]
			}
			projects[c.ComposeProject] = true
		}
		matched, e := q.bindDiscovered(project, service, name, runtime, host, projects, items)
		if e != nil || !matched {
			return nil, e
		}
		if complete {
			_, e = q.exec("update service_runtime_discovery set next_at=null,last_error=null where service_id=? and server_id=? and revision=?", service, host, rev)
		}
		return nil, e
	})
	return e
}

// A staged or retained copy carries the original runtime label. It cannot
// represent the live service until the engine has given it the original name.
func recreationCopy(name string) bool {
	for _, prefix := range []string{"veyops-previous-", "veyops-next-"} {
		if id, ok := strings.CutPrefix(name, prefix); ok && len(id) == 36 && uuid.Validate(id) == nil {
			return true
		}
	}
	return false
}
func runtimeMatch(i dockerinventory.Instance, s selector, runtime string) bool {
	switch s.Kind {
	case "CONTAINER_NAME":
		return i.Type == "DOCKER" && i.Name == s.Name
	case "SYSTEMD_UNIT":
		return i.Type == "SYSTEMD" && i.Name == s.Unit
	case "COMPOSE_SERVICE":
		return i.Type == "DOCKER" && i.Project == s.Project && i.Service == s.Service
	case "RUNTIME_NAME":
		if i.Type == "SYSTEMD" {
			return i.Name == runtime+".service"
		}
		return runtime != "" && !recreationCopy(i.Name) && (i.Runtime == runtime || (i.Runtime == "" && i.Name == runtime))
	}
	return false
}
func (q *request) bindDiscovered(project, service, name, runtime, host string, projects map[string]bool, items []dockerinventory.Instance) (bool, error) {
	old, e := q.rows("select id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,removed_at from service_log_sources where monitor_id=? order by id", service)
	if e != nil {
		return false, e
	}
	c := collection{Mode: "DOCKER", Servers: []string{}, Locations: []location{}}
	var occupied []location
	record := func(l location) {
		if len(c.Locations) == 0 || l.Logs && !c.Enabled {
			c.Mode = l.Type
		}
		c.Enabled = c.Enabled || l.Logs
		c.Locations = append(c.Locations, l)
		if !slices.Contains(c.Servers, l.Server) {
			c.Servers = append(c.Servers, l.Server)
		}
	}
	for _, r := range old {
		l := location{ID: field(r, "id"), Server: field(r, "server_id"), Type: field(r, "type"), Logs: r["enabled"] == int64(1), Monitor: r["monitor_enabled"] == int64(1), Alerts: r["alerts_enabled"] == int64(1)}
		if e = json.Unmarshal([]byte(field(r, "selector_json")), &l.Selector); e != nil {
			return false, e
		}
		if r["removed_at"] == nil {
			record(l)
		}
		if l.Server == host {
			occupied = append(occupied, l)
		}
	}
	matched := false
	var adds []location
	for _, i := range items {
		if i.Type == "DOCKER" && i.Runtime != "" && i.Runtime != runtime {
			continue
		}
		if slices.ContainsFunc(occupied, func(l location) bool { return l.Type == i.Type && runtimeMatch(i, l.Selector, runtime) }) {
			matched = true
			continue
		}
		s := selector{Kind: "RUNTIME_NAME"}
		if i.Type == "DOCKER" && i.Service != "" && i.Project != "" && projects[i.Project] {
			s = selector{Kind: "COMPOSE_SERVICE", Project: i.Project, Service: i.Service}
		}
		if !s.valid(i.Type, runtime) || !runtimeMatch(i, s, runtime) {
			continue
		}
		// A Compose selector covers all replicas. Preserve a user's existing or removed
		// single-container location even if another replica was listed first.
		overlap := slices.ContainsFunc(items, func(other dockerinventory.Instance) bool {
			return other.Type == i.Type && runtimeMatch(other, s, runtime) && slices.ContainsFunc(occupied, func(l location) bool { return l.Type == other.Type && runtimeMatch(other, l.Selector, runtime) })
		})
		if overlap {
			matched = true
			continue
		}
		l := location{ID: uuid.NewString(), Server: host, Type: i.Type, Selector: s, Monitor: true, Alerts: true}
		occupied = append(occupied, l)
		adds = append(adds, l)
		matched = true
	}
	if len(adds) == 0 {
		return matched, nil
	}
	if _, e = q.exec("insert into service_monitors(id,name,project_id,service_id,runtime_name,revision) values(?,?,?,?,?,1) on conflict(id) do update set revision=service_monitors.revision+1", service, name, project, service, runtime); e != nil {
		return false, e
	}
	at := now()
	for _, l := range adds {
		if _, e = q.exec("insert into service_log_sources(id,monitor_id,project_id,service_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,?,?,?,?,0,1,1,?,?,0)", l.ID, service, project, service, host, l.Type, encode(l.Selector), at-300000, at); e != nil {
			return false, e
		}
		if _, e = q.exec("insert into service_monitor_observations(location_id,status,message,instances_json,config_key,next_at,lease_until) values(?,'PENDING','等待首次采样','[]','',?,0)", l.ID, at); e != nil {
			return false, e
		}
		record(l)
	}
	_, e = q.exec("update services set log_settings_json=?,updated_at=?,revision=revision+1 where id=?", encode(c), at, service)
	return true, e
}
