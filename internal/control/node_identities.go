package control

import (
	"database/sql"
	"errors"
	"strings"
)

func isNodeBearer(token string) bool {
	return strings.HasPrefix(token, "vnr_") || strings.HasPrefix(token, "vnc_")
}

func changeNodeIdentity(q *request) (any, error) {
	o, err := q.nodeBody("id", "version", "purpose", "action", "expectedRevision")
	if err != nil {
		return nil, err
	}
	id, err := q.editNodeAccess(o)
	if err != nil {
		return nil, err
	}
	action, purpose, capability := field(o, "action"), field(o, "purpose"), field(o, "id")
	if action != "ISSUE" && action != "ROTATE" && action != "DISABLE" || purpose != "REPORT" && purpose != "RECEIPT" {
		return nil, reject(400, "身份用途或操作无效")
	}
	all, err := q.effectiveNodeBindings([]string{id})
	if err != nil {
		return nil, err
	}
	var b nodeBinding
	for _, v := range all[id] {
		if v.ID == capability {
			b = v
			break
		}
	}
	if b.ID == "" || o["version"] != float64(b.Version) || b.Builtin || purpose == "REPORT" && b.Direction != "REPORT" || purpose == "RECEIPT" && b.Direction != "ACTION" {
		return nil, reject(400, "能力版本与身份用途不匹配")
	}
	var old string
	err = q.row("select status from node_identities where node_id=? and capability_id=? and purpose=?", id, capability, purpose).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if (action == "ISSUE") == (old == "ACTIVE") {
		return nil, reject(409, "身份状态已变化，请刷新后重试")
	}
	var digest any
	token, status := "", "DISABLED"
	if action != "DISABLE" {
		if len(b.routes) > 0 {
			return nil, reject(409, "该能力已使用独立线路，不能再发放 HTTPS 令牌")
		}
		if b.Reason == "NODE_INACTIVE" || !b.Enabled || b.State != "PUBLISHED" {
			return nil, reject(409, "请先启用节点和能力")
		}
		prefix := "vnr_"
		if purpose == "RECEIPT" {
			var count int
			if err = q.row(`select count(*) from node_gateway_devices d join node_gateways g on d.gateway_id=g.id
    join credentials k on k.id=g.credential_id join node_gateway_operations op on op.gateway_id=g.id
    where d.node_id=? and op.capability_id=? and op.capability_version=? and g.status='ACTIVE' and k.status='ACTIVE'`, id, b.ID, b.Version).Scan(&count); err != nil {
				return nil, err
			}
			if count == 0 {
				return nil, reject(409, "请先绑定已允许此动作的网关")
			}
			prefix = "vnc_"
		}
		token = prefix + randomHex(32)
		digest = tokenHash(token)
		status = "ACTIVE"
	}
	_, err = q.exec(`insert into node_identities(node_id,capability_id,capability_version,purpose,status,digest,updated_at) values(?,?,?,?,?,?,?)
 on conflict(node_id,capability_id,purpose) do update set status=excluded.status,capability_version=excluded.capability_version,digest=excluded.digest,revision=node_identities.revision+1,updated_at=excluded.updated_at`, id, b.ID, b.Version, purpose, status, digest, now())
	if err != nil {
		return nil, err
	}
	if err = q.audit("node.identity."+strings.ToLower(action), "node", id, object{"purpose": purpose, "id": b.ID, "version": b.Version}); err != nil {
		return nil, err
	}
	data, err := q.nodeAccess(id)
	if err == nil && token != "" {
		data["token"] = token
	}
	return data, err
}

func (q *request) nodeRate(subject string, limit int) error {
	// Key only by a known identity or gateway, never by arbitrary caller data.
	minute := now() / 60000
	result, e := q.exec(`insert into node_ingress_limits(subject,window_start,hits) values(?,?,1)
 on conflict(subject) do update set window_start=excluded.window_start,hits=case when node_ingress_limits.window_start=excluded.window_start then node_ingress_limits.hits+1 else 1 end
 where node_ingress_limits.window_start<>excluded.window_start or node_ingress_limits.hits<?`, subject, minute, limit)
	if e != nil {
		return e
	}
	count, e := result.RowsAffected()
	if e == nil && count == 0 {
		return reject(429, "请求过于频繁，请稍后再试")
	}
	return e
}

type nodeGrant struct {
	Node, Capability string
	Version          int
	Revision         int64
}

// Never use an administrator session as a fallback on machine endpoints.
// The row lock pins the binding and identity through the data transaction.
func (q *request) nodeGrant(purpose, node string) (nodeGrant, error) {
	var grant nodeGrant
	headers := q.Header.Values("Authorization")
	denied := reject(401, "设备身份无效或已失效")
	p, enabled := q.api.protocol("HTTPS")
	if purpose == "RECEIPT" && q.api.Plan.Draining("https") {
		enabled = true
	}
	if !enabled || !p.Allows(purpose) || node == "" || len(headers) != 1 || !strings.HasPrefix(headers[0], "Bearer ") {
		return grant, denied
	}
	token := strings.TrimPrefix(headers[0], "Bearer ")
	if len(token) != 68 || !(purpose == "REPORT" && strings.HasPrefix(token, "vnr_") || purpose == "RECEIPT" && strings.HasPrefix(token, "vnc_")) {
		return grant, denied
	}
	query := `select i.node_id,i.capability_id,i.capability_version,i.revision from node_identities i
 join node_bindings b on b.node_id=i.node_id and b.capability_id=i.capability_id and b.capability_version=i.capability_version
 join node_capabilities c on c.id=b.capability_id and c.version=b.capability_version
 join nodes n on n.id=b.node_id
 where i.digest=? and i.purpose=? and i.node_id=? and i.status='ACTIVE' and n.state='ACTIVE' and b.enabled=1 and c.state='PUBLISHED'
 and c.builtin=0 and ((i.purpose='REPORT' and c.direction='REPORT') or (i.purpose='RECEIPT' and c.direction='ACTION'))
 and not exists(select 1 from node_channel_routes r where r.node_id=i.node_id and r.capability_id=c.id)`
	if q.api.Database.Dialect == "postgres" {
		query += " for share of n,b,c,i"
	}
	e := q.row(query, tokenHash(token), purpose, node).Scan(&grant.Node, &grant.Capability, &grant.Version, &grant.Revision)
	if errors.Is(e, sql.ErrNoRows) {
		return grant, denied
	}
	if e != nil {
		return grant, e
	}
	return grant, q.nodeRate(purpose+"/"+grant.Node+"/"+grant.Capability, 120)
}
