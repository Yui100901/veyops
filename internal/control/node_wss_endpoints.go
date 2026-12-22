package control

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type socketConfig struct {
	External string   `json:"externalId"`
	Purposes []string `json:"purposes"`
}

func (c socketConfig) valid() bool {
	if !gatewayExternalID.MatchString(c.External) || nodeSecret.MatchString(c.External) || len(c.Purposes) == 0 {
		return false
	}
	for i, p := range c.Purposes {
		if !slices.Contains([]string{"REPORT", "RECEIPT", "DISPATCH"}, p) || slices.Contains(c.Purposes[:i], p) {
			return false
		}
	}
	return true
}

func (a *API) registerWSS() {
	a.socketHandshakes = make(chan struct{}, 32)
	if e := a.protocols.Register("WSS", device.Adapter{Module: "wss", Purposes: []string{"REPORT", "DISPATCH", "RECEIPT"},
		Send: a.sockets.Send, Verify: a.sockets.Verify, Health: func(id string) string { return a.sockets.State(id).State }}); e != nil {
		panic(e)
	}
}
func (a *API) socketRoutes(r chi.Router) {
	a.direct(r, "GET", "node-wss", 200, admin, readSnapshot(admin, func(q *request) (any, error) { return q.socketViews("") }))
	a.route(r, "POST", "node-wss", 201, admin, saveSocket)
	a.route(r, "PATCH", "node-wss/{id}", 200, admin, saveSocket)
	r.Get(socketPath, a.nativeSocket)
}

func (q *request) socketViews(id string) ([]object, error) {
	rows, e := q.rows(`select e.id,e.name,e.credential_id as "credentialId",c.name as "credentialName",c.status as "credentialStatus",
 e.config_json,e.revision,e.status,(select count(distinct node_id) from node_channel_routes r where r.endpoint_id=e.id) as "deviceCount"
 from node_endpoints e join credentials c on c.id=e.credential_id where e.protocol='WSS' and (?='' or e.id=?) order by e.name,e.id`, id, id)
	if e != nil {
		return nil, e
	}
	for _, r := range rows {
		config, err := parseObject(r["config_json"])
		if err != nil {
			return nil, err
		}
		r["config"] = config
		delete(r, "config_json")
		r["connectPath"] = prefix + "node-wss/" + field(r, "id") + "/connect"
		h := q.api.sockets.State(field(r, "id"))
		if !q.api.socketListening.Load() {
			h.State = "NOT_LISTENING"
		}
		if r["status"] != "ACTIVE" || r["credentialStatus"] != "ACTIVE" {
			h.State = "DISABLED"
		}
		r["health"] = h
	}
	return append([]object{}, rows...), nil
}

func saveSocket(q *request) (any, error) {
	o, err := q.nodeBody("name", "config", "credentialId", "status", "expectedRevision")
	if err != nil {
		return nil, err
	}
	if err = q.graphLock(); err != nil {
		return nil, err
	}
	id := chi.URLParam(q.Request, "id")
	create := id == ""
	previous := ""
	if create {
		id = uuid.NewString()
		if o["status"] == nil {
			o["status"] = "ACTIVE"
		}
	} else {
		before, e := q.socketViews(id)
		if e != nil {
			return nil, e
		}
		if len(before) == 0 {
			return nil, reject(404, "WSS 接入不存在")
		}
		current := before[0]
		if err = nodeRevision(o, current["revision"].(int64)); err != nil {
			return nil, err
		}
		previous = field(current, "credentialId")
		for _, k := range []string{"name", "config", "credentialId", "status"} {
			if _, ok := o[k]; !ok {
				o[k] = current[k]
			}
		}
	}
	name, key, status := strings.TrimSpace(field(o, "name")), field(o, "credentialId"), field(o, "status")
	var cfg socketConfig
	if !validText(name, 1, 100) || secretAssignment.MatchString(name) || nodeSecret.MatchString(name) || key == "" || status != "ACTIVE" && status != "DISABLED" || nodeDecode(o["config"], &cfg) != nil || !cfg.valid() {
		return nil, reject(400, "请核对接入名称、设备编号、用途、凭据与状态")
	}
	var used int
	if err = q.row("select count(*) from node_endpoints where id<>? and (credential_id=? or name=?)", id, key, name).Scan(&used); err != nil {
		return nil, err
	}
	if used != 0 {
		return nil, reject(409, "接入名称或凭据已分配，请为每台设备使用独立凭据")
	}
	if err = q.row("select count(*) from node_gateways where credential_id=?", key).Scan(&used); err != nil {
		return nil, err
	}
	if used != 0 {
		return nil, reject(409, "请使用独立设备凭据")
	}
	if key != previous || status == "ACTIVE" {
		secret, _, e := q.gatewayKey(key)
		if e != nil || len(secret) < 24 || strings.Contains(name+cfg.External, secret) {
			return nil, reject(409, "请使用独立的有效 API Key，至少 24 位，不得出现在接入名称和编号中")
		}
	}
	if create {
		_, err = q.exec(`insert into node_endpoints(id,name,protocol,credential_id,config_json,status,created_at,updated_at)values(?,?,'WSS',?,?,?,?,?)`, id, name, key, encode(cfg), status, now(), now())
	} else {
		_, err = q.exec(`update node_endpoints set name=?,credential_id=?,config_json=?,status=?,revision=revision+1,updated_at=? where id=?`, name, key, encode(cfg), status, now(), id)
	}
	if err != nil {
		return nil, err
	}
	if err = q.audit("node.wss.save", "node-endpoint", id, object{"name": name, "status": status, "purposes": cfg.Purposes}); err != nil {
		return nil, err
	}
	rows, err := q.socketViews(id)
	if err != nil {
		return nil, err
	}
	return rows[0], nil
}

func (q *request) checkSocketKey(key string) error {
	var n int
	if err := q.row("select count(*) from node_endpoints where protocol='WSS' and credential_id=?", key).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return reject(409, "原生 WSS 设备凭据不得用作其他接入密钥")
	}
	return nil
}

func socketPolicy(raw string) socketConfig {
	var cfg socketConfig
	if json.Unmarshal([]byte(raw), &cfg) != nil || !cfg.valid() {
		return socketConfig{}
	}
	return cfg
}
