package control

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/Yui100901/veyops/internal/devicesocket"
	"github.com/google/uuid"
)

// A broker connection cannot prove a client is online. For direct and broker
// devices only fresh traffic counts. WSS additionally has a session heartbeat.
func (q *request) observePresence(m deviceMessage, interval int64) error {
	if !q.api.Plan.Has("events") || m.Source.Historical || m.Source.Retained {
		return nil
	}
	if interval <= 0 {
		interval = 300
	}
	expiry := m.Received + max(int64(30000), interval*3000)
	if m.Source.Protocol == "WSS" {
		expiry = m.Received + 5000
	}
	_, err := q.exec(`insert into node_presence(node_id,capability_id,capability_version,protocol,endpoint_id,last_live,expires_at)
 values(?,?,?,?,?,?,?) on conflict(node_id,capability_id,capability_version) do update set
 protocol=excluded.protocol,endpoint_id=excluded.endpoint_id,last_live=excluded.last_live,expires_at=excluded.expires_at
 where excluded.last_live>node_presence.last_live`, m.Node, m.Ref.ID, m.Ref.Version, m.Source.Protocol, m.Source.Endpoint, m.Received, expiry)
	return err
}
func (a *API) connectedSocket(ctx context.Context, i devicesocket.Identity) error {
	if !a.Plan.Has("events") {
		return nil
	}
	work, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	q := a.recoveryRequest(work)
	_, e := q.jobTransaction(func() (any, error) {
		var keys []string
		byKey := map[string]devicesocket.Scope{}
		for scope := range i.Grants {
			if scope.Purpose == "REPORT" || scope.Purpose == "DISPATCH" {
				byKey[scope.Key] = scope
				keys = append(keys, scope.Key)
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			s := byKey[key]
			if err := q.observePresence(deviceMessage{Node: i.Node, Ref: nodeCapabilityRef{s.Key, s.Version}, Source: device.Source{Protocol: "WSS", Endpoint: i.Endpoint}, Received: now()}, 0); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	return e
}
func (q *request) advancePresence(at int64) error {
	if !q.api.Plan.Has("nodes") {
		return nil
	}
	query := `select p.* from node_presence p join nodes n on n.id=p.node_id join node_bindings b on b.node_id=p.node_id
 and b.capability_id=p.capability_id and b.capability_version=p.capability_version
 join node_capabilities c on c.id=b.capability_id and c.version=b.capability_version
 where n.state='ACTIVE' and b.enabled=1 and c.state='PUBLISHED' and lower(p.protocol) in (` + q.listParam() + `) and
 (p.pending_since<>0 or p.state='UNKNOWN' or (p.state='OFFLINE' and p.last_live>p.changed_at) or (p.state='ONLINE' and p.expires_at<=?))
 order by p.pending_since,p.expires_at,p.node_id limit 500`
	if q.api.Database.Dialect == "postgres" {
		query += " for update of p skip locked"
	}
	enabled := []string{}
	for _, module := range []string{"https", "mqtt", "wss"} {
		if q.api.Plan.Has(module) {
			enabled = append(enabled, module)
		}
	}
	if len(enabled) == 0 {
		return nil
	}
	rows, e := q.rows(query, encode(enabled), at)
	if e != nil {
		return e
	}
	for _, r := range rows {
		protocol, endpoint, state := field(r, "protocol"), field(r, "endpoint_id"), field(r, "state")
		latest, expires, pending := r["last_live"].(int64), r["expires_at"].(int64), r["pending_since"].(int64)
		node, cap := field(r, "node_id"), nodeCapabilityRef{field(r, "capability_id"), int(r["capability_version"].(int64))}
		alive := expires > at
		if protocol == "WSS" {
			status := q.api.sockets.State(endpoint)
			alive = status.State == "ONLINE"
			if alive {
				latest = max(latest, status.LastHeartbeat)
				expires = at + 5000
			}
		} else if protocol == "MQTT" && !alive && q.api.mqtt.State(endpoint).State != "ONLINE" {
			// Infrastructure failures must not become one outage event per device.
			expires = at + 30000
			_, e = q.exec("update node_presence set expires_at=?,pending_since=0 where node_id=? and capability_id=? and capability_version=?", expires, node, cap.ID, cap.Version)
			if e != nil {
				return e
			}
			continue
		}
		next := "OFFLINE"
		if alive {
			next = "ONLINE"
		}
		changed := r["changed_at"].(int64)
		switch {
		case state == next:
			pending = 0
		case pending == 0:
			pending = at
		case at-pending >= 5000:
			if state != "UNKNOWN" || alive {
				level := "INFO"
				if !alive {
					level = "WARNING"
				} else if state == "OFFLINE" {
					level = "RECOVERY"
				}
				v := resourceEvent{Source: newResourceRef("NODE", node), Capability: cap, Key: uuid.NewString(), Origin: "PRESENCE", Type: "node." + strings.ToLower(next), Level: level,
					Occurred: at, Received: at, Live: true, Data: object{"state": next}, Evidence: object{"protocol": protocol, "lastLive": latest}}
				if _, e = q.publishResourceEvent(&v); e != nil {
					return e
				}
			}
			state = next
			pending = 0
			changed = at
		}
		if _, e = q.exec("update node_presence set state=?,pending_since=?,changed_at=?,last_live=?,expires_at=? where node_id=? and capability_id=? and capability_version=?", state, pending, changed, latest, expires, node, cap.ID, cap.Version); e != nil {
			return e
		}
	}
	return nil
}

func (q *request) monitorEvent(location, id, kind, status, level string, at int64, muted bool) error {
	if !q.api.Plan.Has("events") || !q.api.Plan.Has("monitor") {
		return nil
	}
	var project, monitor, service string
	if err := q.row(`select coalesce(m.project_id,''),m.id,coalesce(m.service_id,'') from `+q.monitorView()+` m
 join service_log_sources l on l.monitor_id=m.id where l.id=?`, location).Scan(&project, &monitor, &service); err != nil {
		return err
	}
	severity := "INFO"
	switch level {
	case "FAILURE":
		severity = "ERROR"
	case "WARNING":
		severity = "WARNING"
	}
	if strings.HasSuffix(kind, "RECOVERED") {
		severity = "RECOVERY"
	}
	v := resourceEvent{Source: newResourceRef("MONITOR", monitor), Project: project, Origin: "MONITOR", Key: id, Type: "service." + strings.ToLower(kind), Level: severity,
		Occurred: at, Received: now(), Live: !muted, Data: object{"state": status, "change": kind}, Evidence: object{"locationId": location, "serviceId": service, "muted": muted}}
	_, err := q.publishResourceEvent(&v)
	return err
}

// Finished steps and runs are themselves durable. No new delivery code is
// required in the compiler, release provider or legacy notice worker.
func (q *request) bridgeRunEvents(at int64) error {
	if !q.api.Plan.Has("flows") {
		return nil
	}
	for _, origin := range []string{"FLOW", "DELIVERY"} {
		statement := `select r.id,r.project_id,r.id as run_id,r.flow_id,r.status,r.finished_at,'FLOW' as kind,r.flow_id as node_id
    from execution_flow_runs r where r.parent_run_id is null and r.deleted_at is null and r.finished_at>=? and r.status not in ('RUNNING','WAITING','QUEUED','SKIPPED')
    and r.project_id<>? and not exists(select 1 from resource_events v where v.source_kind='PROJECT' and v.source_id=r.project_id and v.origin='FLOW' and v.event_key=r.id)
    order by r.finished_at,r.id limit 100`
		if origin == "DELIVERY" {
			if !q.api.Plan.Has("delivery") {
				continue
			}
			statement = `select s.id,r.project_id,r.id as run_id,r.flow_id,s.status,s.finished_at,s.node_type as kind,s.node_id
    from execution_node_runs s join execution_flow_runs r on r.id=s.run_id where s.node_type in ('BUILD','DEPLOY_ARTIFACT','ROLLBACK_ARTIFACT')
    and r.deleted_at is null and s.finished_at>=? and s.status not in ('RUNNING','WAITING','QUEUED','SKIPPED') and r.project_id<>?
    and not exists(select 1 from resource_events v where v.source_kind='PROJECT' and v.source_id=r.project_id and v.origin='DELIVERY' and v.event_key=s.id)
    order by s.finished_at,s.id limit 100`
		}
		rows, err := q.rows(statement, at-eventRetention, systemProject)
		if err != nil {
			return err
		}
		for _, r := range rows {
			name := map[string]string{"FLOW": "flow", "BUILD": "build", "DEPLOY_ARTIFACT": "release", "ROLLBACK_ARTIFACT": "rollback"}[field(r, "kind")]
			result, level := "failed", "ERROR"
			switch field(r, "status") {
			case "SUCCESS":
				result = "succeeded"
				level = "INFO"
			case "CANCELLED":
				result = "cancelled"
				level = "WARNING"
			}
			project := field(r, "project_id")
			v := resourceEvent{Source: newResourceRef("PROJECT", project), Project: project, Origin: origin, Key: field(r, "id"), Type: name + "." + result, Level: level,
				Trace: field(r, "run_id"), Occurred: r["finished_at"].(int64), Received: at, Live: true,
				Data: object{"status": r["status"], "entryId": r["flow_id"], "runId": r["run_id"], "nodeId": r["node_id"]}}
			if _, err = q.publishResourceEvent(&v); err != nil {
				return err
			}
		}
	}
	return nil
}
