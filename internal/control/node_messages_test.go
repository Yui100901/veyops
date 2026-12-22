package control

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/device"
)

func (f *actionFixture) deliver(src device.Source, o object, status int) object {
	f.t.Helper()
	result, err := f.q.api.ingest(f.t.Context(), src, []byte(encode(o)))
	if status == 200 && err == nil {
		return result
	}
	var p *problem
	if !errors.As(err, &p) || p.status != status {
		f.t.Fatalf("frame %+v: want %d, got %v %+v", o, status, err, result)
	}
	return nil
}

func frame(op, id, status string) object {
	return object{"type": "RECEIPT", "messageId": id, "operationId": op, "observedAt": now(), "capability": object{"key": "power.set", "version": 1}, "status": status}
}

func TestNodeMessages(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		f.registerTestEndpoint("wire", "REPORT", "DISPATCH", "RECEIPT")
		f.registerTestEndpoint("radio", "RECEIPT")
		adapter := f.q.api.protocols["wire"]
		commands := make(chan device.Command, 4)
		adapter.Send = func(_ context.Context, c device.Command) (device.Delivery, error) {
			commands <- c
			return device.Delivery{Acknowledged: true}, nil
		}
		f.q.api.protocols["wire"] = adapter
		f.bindChannels(f.s, "climate.report", routeSpec{"REPORT", "wire", "probe", map[string]string{"temperature": "temp"}})
		src := device.Source{Protocol: "wire", Endpoint: "wire", External: "probe", Revision: 1, Kind: "REPORT", Retained: true}
		reading := climateMessage("cloud.2", now(), 0, 0)
		reading["type"] = "REPORT"
		reading["data"] = object{"temp": 24, "humidity": 61}
		first := f.deliver(src, reading, 200)
		if got := f.deliver(src, reading, 200); encode(first) != encode(got) {
			t.Fatal("replay changed receipt")
		}
		f.count(t, "node_message_records where retained=1", 1)
		f.count(t, "node_reports where data_json=?", 1, encode(object{"temperature": 24, "humidity": 61}))
		reading["nodeId"] = f.a
		f.deliver(src, reading, 400)
		delete(reading, "nodeId")
		reading["data"] = object{"temp": 25, "humidity": 61}
		f.deliver(src, reading, 409)
		src.Revision = 2
		f.deliver(src, reading, 403)
		src.Revision = 1
		src.Kind = "RECEIPT"
		f.deliver(src, reading, 400)
		src.Kind = "REPORT"
		src.CredentialVersion = "old"
		f.deliver(src, reading, 403)
		f.count(t, "node_message_records", 1)

		old := f.previewAction(powerAction(object{"nodeId": f.a}))
		send := routeSpec{"DISPATCH", "wire", "relay", map[string]string{"on": "enabled"}}
		feedback := routeSpec{"RECEIPT", "radio", "receiver", nil}
		f.bindChannels(f.a, "power.set", send, feedback)
		f.bindChannels(f.b, "power.set", controlChannels("wire", "bulb")...)
		f.api("POST", nodeExecutePath, confirmAction(old), 409)
		task := f.submitAction(powerAction(object{"nodeId": f.a}))
		op := f.op(task, f.a)
		stop := f.worker()
		defer stop()
		select {
		case c := <-commands:
			var packet object
			if c.OperationID != op || json.Unmarshal(c.Packet, &packet) != nil || packet["type"] != "COMMAND" || packet["operationId"] != op || at(packet, "parameters", "enabled") != true || packet["nodeId"] != nil || c.Deadline <= now() {
				t.Fatal("invalid wire command", packet)
			}
		case <-time.After(6 * time.Second):
			t.Fatal(f.get("tasks/" + task))
		}
		f.waitOperation(op, "DISPATCHING")
		f.deliver(device.Source{Protocol: "wire", Endpoint: "wire", Revision: 1, External: "bulb"}, frame(op, "other", "SUCCESS"), 403)
		f.deliver(device.Source{Protocol: "wire", Endpoint: "wire", Revision: 1, External: "relay"}, frame(op, "wrong", "SUCCESS"), 403)
		src = device.Source{Protocol: "radio", Endpoint: "radio", Revision: 1, External: "receiver"}
		replay := src
		replay.Retained = true
		f.deliver(replay, frame(op, "replay", "SUCCESS"), 403)
		f.deliver(src, frame(op, "accept", "ACCEPTED"), 200)
		f.waitOperation(op, "ACCEPTED")
		progress := frame(op, "p-1", "")
		delete(progress, "status")
		progress["type"] = "PROGRESS"
		progress["progress"] = 65
		f.deliver(src, progress, 200)
		f.deliver(src, progress, 200)
		progress["messageId"] = "p-2"
		progress["progress"] = 23
		f.deliver(src, progress, 409)
		f.waitOperation(op, "ACCEPTED")
		done := frame(op, "ok", "SUCCESS")
		f.deliver(src, done, 200)
		f.deliver(src, done, 200)
		f.deliver(src, frame(op, "bad", "FAILED"), 409)
		got := f.waitDeviceStatus(task, "SUCCESS")
		if at(items(got["nodeTargets"])[0], "progress") != float64(65) || at(items(got["nodeTargets"])[0], "transportAckedAt") == nil {
			t.Fatal("missing acknowledgement or progress", got)
		}
		f.count(t, "node_receipt_evidence where disposition='CONFLICT'", 1)
		f.bindChannels(f.a, "power.set", controlChannels("wire", "relay")...)
		f.deliver(src, done, 403)
		if len(commands) > 0 {
			t.Fatal("duplicate delivery")
		}
	})
}

func TestNodeMessageInterrupt(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		f.registerTestEndpoint("demo", "DISPATCH", "RECEIPT")
		adapter := f.q.api.protocols["demo"]
		var calls atomic.Int32
		accepted := device.Source{Protocol: "demo", Endpoint: "demo", External: "light", Revision: 1}
		adapter.Send = func(ctx context.Context, c device.Command) (device.Delivery, error) {
			if calls.Add(1) == 1 {
				return device.Delivery{}, device.ErrNotSent
			}
			_, e := f.q.api.ingest(ctx, accepted, []byte(encode(frame(c.OperationID, "2", "ACCEPTED"))))
			if e != nil {
				t.Error(e)
			}
			return device.Delivery{}, context.DeadlineExceeded
		}
		f.q.api.protocols["demo"] = adapter
		f.bindChannels(f.a, "power.set", controlChannels("demo", "light")...)
		stop := f.worker()
		one := powerAction(object{"nodeId": f.a})
		task := f.submitAction(one)
		f.waitDeviceStatus(task, "FAILED")
		f.count(t, "node_action_targets where status='FAILED' and sent_at is null", 1)
		task = f.submitAction(one)
		op := f.op(task, f.a)
		f.waitDeviceStatus(task, "NEEDS_ATTENTION")
		stop()
		stop = f.worker()
		defer stop()
		if result := f.deliver(accepted, frame(op, "3", "SUCCESS"), 200); result["disposition"] != "LATE" {
			t.Fatal(result)
		}
		f.waitOperation(op, "NEEDS_ATTENTION")
		f.api("POST", nodePreviewPath, one, 409)
		if calls.Load() != 2 {
			t.Fatal("replayed an ambiguous operation")
		}
	})
}

func TestNodeMessageSerialization(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		path := "nodes/" + f.a
		f.patch(path, object{"expectedRevision": f.get(path)["revision"], "bindings": []object{nodeRef("power.offAfter")}})
		sent := make(chan device.Command, 2)
		for _, endpoint := range []string{"serial", "parallel"} {
			f.registerTestEndpoint(endpoint, "DISPATCH", "RECEIPT")
			p := f.q.api.protocols[endpoint]
			p.Send = func(ctx context.Context, c device.Command) (device.Delivery, error) {
				sent <- c
				return device.Delivery{Acknowledged: true}, nil
			}
			f.q.api.protocols[endpoint] = p
		}
		f.bindChannels(f.a, "power.set", controlChannels("serial", "p-7")...)
		f.bindChannels(f.a, "power.offAfter", controlChannels("parallel", "x-1")...)
		first := f.submitAction(powerAction(object{"nodeId": f.a}))
		second := f.submitAction(actionInput(object{"nodeId": f.a}, "power.offAfter", object{"minutes": 10}))
		defer f.worker()()
		if driver == "postgres" {
			defer f.worker()()
		}
		reply := func(task, endpoint, capability string) {
			t.Helper()
			select {
			case c := <-sent:
				if c.Endpoint != endpoint || c.OperationID != f.op(task, f.a) {
					t.Fatal("wrong endpoint or operation")
				}
				o := frame(c.OperationID, c.OperationID, "SUCCESS")
				o["capability"] = object{"key": capability, "version": 1}
				if task == first {
					select {
					case <-sent:
						t.Fatal("simultaneous operation on same node")
					case <-time.After(350 * time.Millisecond):
					}
					f.count(t, "node_action_targets where task_id=? and status='PENDING'", 1, second)
				}
				f.deliver(device.Source{Endpoint: endpoint, Protocol: endpoint, External: c.External, Revision: c.Revision}, o, 200)
			case <-time.After(7 * time.Second):
				t.Fatal(f.get("tasks/" + task))
			}
		}
		reply(first, "serial", "power.set")
		reply(second, "parallel", "power.offAfter")
		f.waitDeviceStatus(first, "SUCCESS")
		f.waitDeviceStatus(second, "SUCCESS")
	})
}
