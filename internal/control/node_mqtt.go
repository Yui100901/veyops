package control

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/Yui100901/veyops/internal/mqttlink"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func (a *API) registerMQTT() {
	if err := a.protocols.Register("MQTT", device.Adapter{Module: "mqtt", Purposes: []string{"REPORT", "DISPATCH", "RECEIPT"},
		Send: a.mqtt.Send, Verify: a.mqtt.Verify,
		Health:    func(id string) string { return a.mqtt.State(id).State },
		Subscribe: a.subscribeMQTT, Probe: a.probeMQTT,
	}); err != nil {
		panic(err)
	}
}

func (a *API) mqttRoutes(r chi.Router) {
	a.direct(r, "GET", "node-mqtt", 200, admin, readSnapshot(admin, func(q *request) (any, error) { return q.mqttViews("") }))
	a.route(r, "POST", "node-mqtt", 201, admin, saveMQTT)
	a.route(r, "PATCH", "node-mqtt/{id}", 200, admin, saveMQTT)
	a.direct(r, "POST", "node-mqtt/{id}/test", 200, admin, testMQTT)
}

func (a *API) RunMQTT(ctx context.Context) {
	if p, ok := a.protocols["MQTT"]; ok && a.Plan.Installed("mqtt") && p.Subscribe != nil {
		_ = p.Subscribe(ctx, func(c context.Context, s device.Source, b []byte) error { _, e := a.ingest(c, s, b); return e })
	}
}

func (a *API) subscribeMQTT(ctx context.Context, receive device.Receiver) error {
	defer a.mqtt.Stop()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		changed := a.Plan.Changed()
		if !a.Plan.Receipt("mqtt") {
			a.mqtt.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-changed:
				continue
			}
		}
		wanted, e := a.recoveryRequest(ctx).mqttEndpoints("")
		if e == nil {
			a.mqtt.Reconcile(ctx, wanted, receive)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

var brokerAccount = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.@:-]{0,95}$")

func brokerAddress(c *mqttlink.Config) (string, string, error) {
	u, e := url.Parse(c.Origin)
	scheme := "mqtts"
	if c.Transport == "WSS" {
		scheme = "wss"
	}
	if e != nil || u.Scheme != scheme || c.Origin != scheme+"://"+u.Host || u.Port() == "" || u.User != nil || !brokerAccount.MatchString(c.Username) {
		return "", "", reject(400, "请输入 "+scheme+"://主机:端口 和有效的 Broker 用户名，路径请单独填写")
	}
	host, pinned, e := gatewayEndpoint("https://"+u.Host, c.Address)
	if e != nil {
		return "", "", reject(400, "请提供合法的 Broker 主机名、端口和固定单播 IP")
	}
	if e = c.Normalize(); e != nil {
		return "", "", reject(400, e.Error())
	}
	return host, pinned, nil
}

func (q *request) mqttEndpoints(id string) (map[string]mqttlink.Endpoint, error) {
	rows, err := q.rows(`select e.id,e.config_json,e.credential_id,e.revision from node_endpoints e
 join credentials c on c.id=e.credential_id where e.protocol='MQTT' and e.status='ACTIVE' and c.status='ACTIVE' and (?='' or e.id=?)`, id, id)
	if err != nil {
		return nil, err
	}
	out := map[string]mqttlink.Endpoint{}
	for _, row := range rows {
		e := mqttlink.Endpoint{ID: field(row, "id"), Revision: row["revision"].(int64)}
		if json.Unmarshal([]byte(field(row, "config_json")), &e.Config) != nil {
			continue
		}
		if e.Host, e.Pinned, err = brokerAddress(&e.Config); err != nil {
			continue
		}
		if e.Password, e.CredentialVersion, err = q.gatewayKey(field(row, "credential_id")); err != nil {
			continue
		}
		out[e.ID] = e
	}
	return out, nil
}

func (q *request) mqttViews(id string) ([]object, error) {
	rows, e := q.rows(`select e.id,e.name,e.credential_id as "credentialId",c.name as "credentialName",c.status as "credentialStatus",
 e.config_json,e.revision,e.status,(select count(distinct node_id) from node_channel_routes r where r.endpoint_id=e.id) as "deviceCount"
 from node_endpoints e join credentials c on c.id=e.credential_id where e.protocol='MQTT' and (?='' or e.id=?) order by e.name,e.id`, id, id)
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
		health := q.api.mqtt.State(field(r, "id"))
		if r["status"] != "ACTIVE" || r["credentialStatus"] != "ACTIVE" {
			health = mqttlink.Health{State: "DISABLED"}
		}
		r["health"] = health
	}
	return append([]object{}, rows...), nil
}

func saveMQTT(q *request) (any, error) {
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
		before, e := q.mqttViews(id)
		if e != nil {
			return nil, e
		}
		if len(before) == 0 {
			return nil, reject(404, "MQTT 接入不存在")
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
	name, credential, status := strings.TrimSpace(field(o, "name")), field(o, "credentialId"), field(o, "status")
	if !validText(name, 1, 100) || secretAssignment.MatchString(name) || nodeSecret.MatchString(name) || credential == "" || status != "ACTIVE" && status != "DISABLED" {
		return nil, reject(400, "请核对接入名称、凭据与状态")
	}
	var config mqttlink.Config
	if e := nodeDecode(o["config"], &config); e != nil {
		return nil, e
	}
	_, addr, e := brokerAddress(&config)
	if e != nil {
		return nil, e
	}
	if err = q.checkSocketKey(credential); err != nil {
		return nil, err
	}
	if credential != previous || status == "ACTIVE" {
		secret, _, e := q.gatewayKey(credential)
		if e != nil {
			return nil, reject(409, "请选择有效的 API Key 作为 Broker 密码")
		}
		if len(secret) < 8 || strings.Contains(encode(config)+name, secret) || nodeSecret.MatchString(encode(config)) {
			return nil, reject(400, "密码至少 8 位且不能写入公开配置")
		}
	}
	existing, e := q.rows("select name,protocol,config_json,status from node_endpoints where id<>?", id)
	if e != nil {
		return nil, e
	}
	for _, r := range existing {
		if r["name"] == name {
			return nil, reject(409, "接入名称已存在")
		}
		if r["protocol"] != "MQTT" || r["status"] != "ACTIVE" || status != "ACTIVE" {
			continue
		}
		var other mqttlink.Config
		if json.Unmarshal([]byte(field(r, "config_json")), &other) != nil {
			continue
		}
		_, pinned, _ := brokerAddress(&other)
		if pinned == addr && other.Prefix == config.Prefix {
			return nil, reject(409, "同一 Broker 上不能重复接管同一主题前缀")
		}
	}
	if create {
		_, err = q.exec(`insert into node_endpoints(id,name,protocol,credential_id,config_json,status,created_at,updated_at)values(?,?,'MQTT',?,?,?,?,?)`, id, name, credential, encode(config), status, now(), now())
	} else {
		_, err = q.exec(`update node_endpoints set name=?,credential_id=?,config_json=?,status=?,revision=revision+1,updated_at=? where id=?`, name, credential, encode(config), status, now(), id)
	}
	if err != nil {
		return nil, err
	}
	if err = q.audit("node.mqtt.save", "node-endpoint", id, object{"name": name, "status": status}); err != nil {
		return nil, err
	}
	rows, err := q.mqttViews(id)
	if err != nil {
		return nil, err
	}
	return rows[0], nil
}

func (a *API) probeMQTT(ctx context.Context, id string) error {
	endpoints, e := a.recoveryRequest(ctx).mqttEndpoints(id)
	if e != nil {
		return e
	}
	target, ok := endpoints[id]
	if !ok {
		return reject(409, "接入或凭据未启用")
	}
	if err := mqttlink.Probe(ctx, target); err != nil {
		return reject(502, err.Error())
	}
	return nil
}

func testMQTT(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	_, err := q.write(admin, false, func(q *request) (any, error) {
		o, e := q.nodeBody("expectedRevision")
		if e != nil {
			return nil, e
		}
		rows, e := q.mqttViews(id)
		if e != nil {
			return nil, e
		}
		if len(rows) == 0 {
			return nil, reject(404, "接入不存在")
		}
		if e = nodeRevision(o, rows[0]["revision"].(int64)); e != nil {
			return nil, e
		}
		if e = q.nodeRate("mqtt-test/"+id, 10); e != nil {
			return nil, e
		}
		return nil, q.audit("node.mqtt.test", "node-endpoint", id, nil)
	})
	if err != nil {
		return nil, err
	}
	p, ok := q.api.protocol("MQTT")
	if !ok || p.Probe == nil {
		return nil, reject(409, "协议未启用")
	}
	if err = p.Probe(q.Context(), id); err != nil {
		return nil, err
	}
	return object{"connected": true}, nil
}
