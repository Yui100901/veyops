package control

import (
	"strings"
	"testing"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/Yui100901/veyops/internal/taskworker"
)

func TestMQTTBoundary(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		secret := "broker-password-private"
		k := f.create("credentials", object{"name": "Broker", "type": "API_KEY", "secret": object{"apiKey": secret}})
		cfg := object{"origin": "mqtts://peer.invalid:8883", "address": "192.0.2.12", "username": "platform"}
		create := object{"name": "lab", "config": cfg, "credentialId": k["id"]}
		for _, bad := range []string{"mqtt://peer.invalid:1883", "mqtts://peer.invalid:8883/?user=op", "mqtts://user@peer.invalid:8883", "mqtts://169.254.169.254:8883", "mqtts://127.0.0.1:8883"} {
			f.api("POST", "node-mqtt", object{"name": "bad", "config": object{"origin": bad, "address": "192.0.2.12", "username": "platform"}, "credentialId": k["id"]}, 400)
		}
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.api("POST", "node-mqtt", create, 403)
		f.api("GET", "node-mqtt", nil, 403)
		f.put(t, "update users set role='ADMIN' where id='u'")
		ep := f.create("node-mqtt", create)
		id := field(ep, "id")
		if id == "" || strings.Contains(encode(ep), secret) || at(ep, "config", "prefix") != "veyops/v1" {
			t.Fatal("invalid projection")
		}
		f.bindChannels(f.a, "power.set", controlChannels(id, "socket")...)
		intent := powerAction(object{"nodeId": f.a})
		stale := f.previewAction(intent)
		f.patch("node-mqtt/"+id, object{"expectedRevision": 1, "name": "changed"})
		f.api("PATCH", "node-mqtt/"+id, object{"expectedRevision": 1, "name": "changed"}, 409)
		f.api("POST", nodeExecutePath, confirmAction(stale), 409)
		task := f.submitAction(intent)
		q := taskworker.NewQueue(f.q.api.Database)
		q.NodeActions = f.q.api
		var err error
		q.Plan, err = modules.Resolve("core,access,credentials,resources,nodes,https,actions")
		if err != nil {
			t.Fatal(err)
		}
		if err = q.CheckHandoff(t.Context(), true); err == nil || !strings.Contains(err.Error(), task) {
			t.Fatal("handoff admitted MQTT task without MQTT", err)
		}
		q.Plan, err = modules.Resolve("core,access,credentials,resources,nodes,mqtt,actions")
		if err != nil {
			t.Fatal(err)
		}
		if err = q.CheckHandoff(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		f.patch("credentials/"+field(k, "id"), object{"status": "DISABLED"})
		f.api("POST", nodePreviewPath, intent, 409)
		f.count(t, "node_endpoints where protocol='MQTT' and revision=3", 1)
		f.count(t, "node_endpoints where config_json like ?", 0, "%"+secret+"%")
		f.count(t, "audit_logs where details_json like ?", 0, "%"+secret+"%")
		defer f.worker()()
		f.waitDeviceStatus(task, "FAILED")
		f.count(t, "node_action_targets where sent_at is null and status='FAILED'", 1)
	})
}
