package control

import (
	"encoding/json"
	"slices"
)

type nodeBinding struct {
	routes     []channelRoute
	Protocol   string `json:"protocol,omitempty"`
	CanControl bool   `json:"canControl"`
	nodeCapability
	Enabled         bool                 `json:"enabled"`
	Source          string               `json:"source"`
	BindingRevision int64                `json:"bindingRevision"`
	Limits          map[string]nodeLimit `json:"limits"`
	Interval        int                  `json:"intervalSeconds,omitempty"`
	Ready           bool                 `json:"ready"`
	Reason          string               `json:"reason,omitempty"`
}

type nodeBindingInput struct {
	ID       string               `json:"id"`
	Version  int                  `json:"version"`
	Enabled  *bool                `json:"enabled,omitempty"`
	Limits   map[string]nodeLimit `json:"limits,omitempty"`
	Interval int                  `json:"intervalSeconds,omitempty"`
}

// Resolve runtime readiness separately from membership and capability
// intersection. No probe, command, or gateway contact is performed here.
func (q *request) effectiveNodeBindings(ids []string) (map[string][]nodeBinding, error) {
	result := map[string][]nodeBinding{}
	if len(ids) == 0 {
		return result, nil
	}
	query := `select b.node_id,b.enabled,b.source,b.revision,b.limits_json,b.interval_seconds,n.state,
        c.id,c.version,c.name,c.state,c.direction,c.adapter,c.permission,c.batch,c.fields_json,c.result_json,c.builtin,c.revision,c.policy_json,
        case when s.is_active=1 and s.host_key_fingerprint<>'' and k.nonce<>'' then 1 else 0 end,
        case when c.direction='ACTION' and c.builtin=0 and exists(
          select 1 from node_action_targets x where x.status='NEEDS_ATTENTION'
          and (x.node_id=n.id or (x.gateway_id=d.gateway_id and x.external_id=d.external_id))) then -1
        when i.purpose='REPORT' and c.direction='REPORT' or i.purpose='RECEIPT' and c.direction='ACTION' and c.builtin=0 and op.gateway_id is not null and ck.id is not null then 1 else 0 end
        from node_bindings b join nodes n on n.id=b.node_id
        join node_capabilities c on c.id=b.capability_id and c.version=b.capability_version
        left join servers s on n.server_id=s.id
        left join credentials k on k.id=s.credential_id and k.status='ACTIVE' and k.type in ('SSH_PASSWORD','SSH_KEY')
        left join node_identities i on i.node_id=b.node_id and i.capability_id=c.id and i.capability_version=c.version and i.status='ACTIVE'
        left join node_gateway_devices d on d.node_id=b.node_id
        left join node_gateways g on g.id=d.gateway_id and g.status='ACTIVE'
        left join credentials ck on ck.id=g.credential_id and ck.type='API_KEY' and ck.status='ACTIVE' and ck.nonce<>''
        left join node_gateway_operations op on op.gateway_id=g.id and op.capability_id=c.id and op.capability_version=c.version
        where b.node_id in (` + q.listParam() + ") order by b.node_id,c.id"
	routes, err := q.channelRoutes(ids)
	if err != nil {
		return nil, err
	}
	rows, err := q.db().QueryContext(q.Context(), q.bind(query), encode(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b nodeBinding
		var id, state, limits, fields, resultFields, policy string
		var enabled, batch, builtin, ssh, device int
		if err = rows.Scan(&id, &enabled, &b.Source, &b.BindingRevision, &limits, &b.Interval, &state, &b.ID, &b.Version, &b.Name, &b.State, &b.Direction, &b.Adapter, &b.Permission, &batch, &fields, &resultFields, &builtin, &b.Revision, &policy, &ssh, &device); err != nil {
			return nil, err
		}
		b.Enabled = enabled == 1
		b.Batch = batch == 1
		b.Builtin = builtin == 1
		if err = b.readPolicy(policy); err != nil {
			return nil, err
		}
		b.Protocol = "GATEWAY"
		if b.Builtin {
			b.Protocol = "SSH"
		} else if b.Direction == "REPORT" {
			b.Protocol = "HTTPS"
		}
		if b.Direction != "REPORT" {
			b.Interval = 0
		}
		if err = json.Unmarshal([]byte(limits), &b.Limits); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(fields), &b.Fields); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(resultFields), &b.Result); err != nil {
			return nil, err
		}
		if b.Fields, err = narrowedNodeFields(b.Fields, b.Limits); err != nil {
			return nil, err
		}
		b.routes = routes[id][b.ID]
		if len(b.routes) > 0 {
			b.Protocol = b.routes[0].Protocol
			if device != -1 {
				device = nodeBit(q.validRoutes(id, b))
			}
		} else if !b.Builtin && !q.api.Plan.Has("https") {
			device = 0
		}
		switch {
		case state != "ACTIVE":
			b.Reason = "NODE_INACTIVE"
		case !b.Enabled || b.State != "PUBLISHED":
			b.Reason = "DISABLED"
		case device == -1:
			b.Reason = "REVIEW_REQUIRED"
		case b.Adapter == "SSH" && ssh == 1, device == 1:
			b.Ready = true
		default:
			b.Reason = "NOT_CONFIGURED"
		}
		b.CanControl = q.canControlNode(b)
		result[id] = append(result[id], b)
	}
	return result, rows.Err()
}

func (q *request) applyNodeBindings(id string, t nodeTemplate, raw any, applyTemplate bool) error {
	var changes []nodeBindingInput
	if raw != nil {
		if err := nodeDecode(raw, &changes); err != nil {
			return err
		}
	}
	if len(changes) > 64 {
		return reject(400, "单个节点最多配置 64 项能力")
	}
	existing, err := q.effectiveNodeBindings([]string{id})
	if err != nil {
		return err
	}
	current := map[string]nodeBinding{}
	for _, b := range existing[id] {
		current[b.ID] = b
	}
	seen := map[string]bool{}
	for _, change := range changes {
		if change.ID == "" || seen[change.ID] {
			return reject(400, "实例能力标识重复或缺失")
		}
		seen[change.ID] = true
	}
	if applyTemplate {
		for _, ref := range t.Defaults {
			if !seen[ref.ID] {
				changes = append(changes, nodeBindingInput{ID: ref.ID, Version: ref.Version})
				seen[ref.ID] = true
			}
		}
		// Preserve instance additions and explicitly disabled capabilities.
		// Retired template defaults remain inspectable but cannot execute.
		for _, old := range existing[id] {
			if old.Source == "TEMPLATE" && !seen[old.ID] && old.Enabled {
				if _, err = q.exec("update node_bindings set enabled=0,revision=revision+1 where node_id=? and capability_id=?", id, old.ID); err != nil {
					return err
				}
			}
		}
	}
	total := len(current)
	for _, change := range changes {
		old, exists := current[change.ID]
		if !exists {
			total++
		}
		if total > 64 {
			return reject(400, "单个节点最多配置 64 项能力")
		}
		c, err := q.nodeCapability(change.ID, change.Version)
		if err != nil {
			return err
		}
		if (t.ID == "server") != c.Builtin || c.Builtin && (c.ID != "server.exec" || c.Version != 1 || len(change.Limits) > 0) {
			return reject(400, "能力与节点类型不兼容")
		}
		enabled := !exists || old.Enabled
		if change.Enabled != nil {
			enabled = *change.Enabled
		}
		if c.State != "PUBLISHED" && (!exists || old.Version != change.Version || enabled) {
			return reject(400, "能力版本未发布或已停用")
		}
		source := "INSTANCE"
		if slices.Contains(t.Defaults, nodeCapabilityRef{change.ID, change.Version}) {
			source = "TEMPLATE"
		}
		limits := change.Limits
		if limits == nil && old.Version == change.Version {
			limits = old.Limits
		}
		if limits == nil {
			limits = map[string]nodeLimit{}
		}
		if _, err = narrowedNodeFields(c.Fields, limits); err != nil {
			return err
		}
		if change.Interval != 0 && (c.Direction != "REPORT" || change.Interval < 1 || change.Interval > 86400) {
			return reject(400, "仅上报能力可设置 1–86400 秒的采集周期")
		}
		interval := change.Interval
		if interval == 0 {
			interval = old.Interval
		}
		if interval == 0 {
			interval = 300
		}
		if exists && old.Version == change.Version && old.Enabled == enabled && old.Source == source && encode(old.Limits) == encode(limits) && (c.Direction != "REPORT" || old.Interval == interval) {
			continue
		}
		if exists && old.Version != change.Version {
			if _, err = q.exec("delete from node_channel_routes where node_id=? and capability_id=?", id, change.ID); err != nil {
				return err
			}
			if _, err = q.exec("delete from node_identities where node_id=? and capability_id=?", id, change.ID); err != nil {
				return err
			}
		}
		_, err = q.exec(`insert into node_bindings(node_id,capability_id,capability_version,enabled,source,limits_json,interval_seconds) values(?,?,?,?,?,?,?)
            on conflict(node_id,capability_id) do update set capability_version=excluded.capability_version,enabled=excluded.enabled,source=excluded.source,
            limits_json=excluded.limits_json,interval_seconds=excluded.interval_seconds,revision=node_bindings.revision+1`, id, change.ID, change.Version, nodeBit(enabled), source, encode(limits), interval)
		if err != nil {
			return err
		}
	}
	return nil
}
