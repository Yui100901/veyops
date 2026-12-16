package control

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/Yui100901/veyops/internal/catalog"
	"github.com/google/uuid"
)

func (q *request) probeSettings(lock bool) (object, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	row, err := q.diagnosticAddress(strings.ToLower(id), lock)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, reject(404, "服务访问地址不存在")
	}
	href := probeURL(row)
	location := "管理端"
	if row["serverId"] != nil {
		location = field(row, "location")
		if location == "" {
			location = "已停用的探测位置"
		}
	}
	var summary any
	if row["enabled"] == int64(1) {
		summary = catalog.AddressProbe(row, href)
	}
	return object{"addressId": row["id"], "url": href, "revision": row["revision"], "serverId": row["serverId"], "locationName": location,
		"enabled": row["enabled"] == int64(1), "intervalSeconds": row["intervalSeconds"], "failureThreshold": row["failureThreshold"],
		"certificateWarningDays": row["days"], "summary": summary}, nil
}

func (q *request) getAddressProbe() (any, error) { return q.probeSettings(false) }

func (q *request) setAddressProbe() (any, error) {
	b, err := q.body("enabled", "expectedRevision", "expectedUrl", "serverId", "intervalSeconds", "failureThreshold", "certificateWarningDays")
	if err != nil {
		return nil, err
	}
	enabled, ok := b["enabled"].(bool)
	raw, hasServer := b["serverId"]
	if !ok || !hasServer || !inRange(b["expectedRevision"], 0, 1<<53-1, true) || !inRange(b["intervalSeconds"], 30, 86400, true) || !inRange(b["failureThreshold"], 1, 20, true) || !inRange(b["certificateWarningDays"], 1, 365, true) {
		return nil, reject(400, "地址探测设置无效")
	}
	if raw != nil {
		id, ok := raw.(string)
		if !ok || len(id) != 36 || uuid.Validate(id) != nil {
			return nil, reject(400, "探测位置标识无效")
		}
		b["serverId"] = strings.ToLower(id)
	}
	if _, err = q.exec("update address_probe_guard set id=1 where id=1"); err != nil {
		return nil, err
	}
	old, err := q.probeSettings(true)
	if err != nil {
		return nil, err
	}
	rev := int64(b["expectedRevision"].(float64))
	// An address with no probe row yet can change while its probe revision stays zero.
	if rawURL, provided := b["expectedUrl"]; provided {
		value, ok := rawURL.(string)
		if !ok {
			return nil, reject(400, "服务地址参数无效")
		}
		if value != field(old, "url") {
			return nil, reject(409, "服务地址已变化，请载入最新设置")
		}
		delete(b, "expectedUrl") // Never include URL query parameters in the audit record.
	}
	if old["revision"] != rev {
		return nil, reject(409, "地址探测设置已更新，请刷新后再保存")
	}
	if enabled {
		u, e := url.Parse(field(old, "url"))
		if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, reject(400, "请先登记不含凭据的 HTTP(S) 服务地址")
		}
	}
	if b["serverId"] != nil && (enabled || b["serverId"] != old["serverId"]) {
		var permitted bool
		err = q.row(`select exists(select 1 from servers s join credentials c on c.id=s.credential_id
			where s.id=? and s.is_active=1 and s.automatic_execution_credential_nonce=c.nonce and c.nonce<>''
			and s.host_key_fingerprint is not null and s.host_key_fingerprint<>'' and c.status='ACTIVE' and c.type in ('SSH_PASSWORD','SSH_KEY'))`, b["serverId"]).Scan(&permitted)
		if err != nil {
			return nil, err
		}
		if !permitted {
			return nil, reject(400, "请选择已授权自动执行的启用服务器")
		}
	}
	for _, k := range []string{"intervalSeconds", "failureThreshold", "certificateWarningDays"} {
		b[k] = int64(b[k].(float64))
	}
	if b["enabled"] == old["enabled"] && b["serverId"] == old["serverId"] && b["intervalSeconds"] == old["intervalSeconds"] && b["failureThreshold"] == old["failureThreshold"] && b["certificateWarningDays"] == old["certificateWarningDays"] {
		return old, nil
	}
	flag := 0
	if enabled {
		flag = 1
	}
	res, err := q.exec(`insert into address_probes(address_id,revision,enabled,server_id,interval_seconds,failure_threshold,certificate_days,next_at,lease,lease_until,current_json)
		values(?,?,?,?,?,?,?,0,null,0,null) on conflict(address_id) do update set revision=excluded.revision,enabled=excluded.enabled,
		server_id=excluded.server_id,interval_seconds=excluded.interval_seconds,failure_threshold=excluded.failure_threshold,
		certificate_days=excluded.certificate_days,next_at=0,lease=null,lease_until=0,current_json=null where address_probes.revision=?`,
		old["addressId"], rev+1, flag, b["serverId"], b["intervalSeconds"], b["failureThreshold"], b["certificateWarningDays"], rev)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, reject(409, "地址探测设置已更新，请刷新后再保存")
	}
	delete(b, "expectedRevision")
	b["revision"] = rev + 1
	if err = q.audit("service.address.probe.configure", "service-address", old["addressId"], b); err != nil {
		return nil, err
	}
	return q.probeSettings(false)
}

func (q *request) probeSampleHistory() (any, error) {
	page := 1
	query := q.URL.Query()
	if len(query) > 0 {
		if len(query) != 1 || len(query["page"]) != 1 {
			return nil, reject(400, "页码无效")
		}
		n, err := strconv.Atoi(query.Get("page"))
		if err != nil || n < 1 || n > 1000000 {
			return nil, reject(400, "页码无效")
		}
		page = n
	}
	settings, err := q.probeSettings(false)
	if err != nil {
		return nil, err
	}
	id := settings["addressId"]
	var total int
	if err = q.row("select count(*) from address_probe_samples where address_id=?", id).Scan(&total); err != nil {
		return nil, err
	}
	rows, err := q.rows("select sample_json from address_probe_samples where address_id=? order by checked_at desc,id desc limit 20 offset ?", id, (page-1)*20)
	if err != nil {
		return nil, err
	}
	out := make([]object, 0, len(rows))
	for _, r := range rows {
		v, err := parseObject(r["sample_json"])
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return object{"items": out, "total": total, "page": page, "pageSize": 20}, nil
}
