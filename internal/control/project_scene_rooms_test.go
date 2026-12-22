package control

import (
	"fmt"
	"github.com/google/uuid"
	"sync"
	"testing"
)

// Use the public node, group, grant, scene, publication and event APIs. One
// subscription covers all thermometers. Every action grant is room-specific.
func TestProjectSceneRooms(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := &actionFixture{nodeFixture: newNodeFixture(t, driver, location)}
		f.q.api.NodeActionReady = func() bool { return true }
		g := f.graph()
		action := nodeActionDef("power.set", nodeOnField())
		action["policy"] = object{"automation": true}
		f.create("node-capabilities", action)
		f.create("node-capabilities", climateDef())
		for _, kind := range []string{"sensor", "ac", "light"} {
			cap := "power.set"
			if kind == "sensor" {
				cap = "climate.report"
			}
			f.create("node-types", object{"id": kind, "name": kind, "categoryId": "iot", "state": "PUBLISHED", "defaults": []object{nodeRef(cap)}})
		}
		f.gateway = f.registerGateway("会议室")
		rule := "ev-" + uuid.NewString()
		sensor := sceneRole{ID: "temp", Name: "温度", Kind: "NODE", Min: 1, Max: 1, Operations: []string{"SUBSCRIBE"}, Capability: nodeCapabilityRef{"climate.report", 1}, Outputs: map[string]string{"temperature": "number"}}
		spec := sceneSpec{Roles: []sceneRole{sensor, scenePower("ac", 1, "AUTOMATE"), scenePower("lights", 3, "AUTOMATE")}}
		var sources, tokens []string
		var targets [][]string
		for i := range 100 {
			id := fmt.Sprint(101 + i)
			source := f.device("sensor", "温度计 "+id)
			sources = append(sources, source)
			if i < 2 {
				tokens = append(tokens, f.identity(source, "climate.report", "REPORT", "ISSUE"))
			}
			var devices []string
			for j := range 4 {
				kind := "light"
				if j == 0 {
					kind = "ac"
				}
				name := fmt.Sprintf("%s-%s-%d", id, kind, j)
				node := f.device(kind, name)
				key := f.link(node, field(f.gateway, "id"), name)
				if f.ga == "" {
					f.ga = key
				}
				devices = append(devices, node)
			}
			group := f.group("灯组 "+id, devices[1:]...)
			targets = append(targets, devices)
			spec.Instances = append(spec.Instances, testRoom(id, map[string]sceneBinding{
				"ac":     f.sceneActionBinding(devices[0], "", rule),
				"lights": f.sceneActionBinding("", field(group, "id"), rule),
			}))
		}
		f.count(t, "nodes where type_id in ('sensor','ac','light')", 500)
		group := f.group("全部会议室温度计", sources...)
		terms := grantTerms{Subject: "u", Ref: newResourceRef("NODE_GROUP", field(group, "id")), Purpose: "SUBSCRIBE", Capability: sensor.Capability, Fields: []string{"temperature"}}
		grant := fixtureGrantID(f.issueProjectGrant(f.project, terms))
		for i, source := range sources {
			spec.Instances[i].Bindings["temp"] = sceneBinding{Node: source, Grants: []string{grant}}
		}
		t.Log("500 synthetic devices, 101 groups, 201 grants")
		spec.Instances[1].Bindings["temp"] = spec.Instances[0].Bindings["temp"]
		f.scenePreview(spec, 0, 409)
		spec.Instances[1].Bindings["temp"] = sceneBinding{Node: sources[1], Grants: []string{grant}}
		saved := f.configureScenes(spec, 0)
		if len(items(saved["instances"])) != 100 {
			t.Fatal("incomplete batch")
		}
		def := graphCanvas([]any{
			eventStart("start"),
			graphStep("cool", "RESOURCE_ACTION", object{"resourceAction": rolePower("ac")}),
			graphStep("lamp", "RESOURCE_ACTION", object{"resourceAction": rolePower("lights")}),
			graphStep("end", "END"),
		}, []any{edge("start", "cool"), edge("cool", "lamp"), edge("lamp", "end")}, []any{graphEnd("start", "end")})
		g.publish(def)
		f.count(t, "execution_graphs where project_id=?", 1, f.project)
		cond := heatCondition()
		cond["durationSeconds"], cond["reentrySeconds"] = 0, 0
		prop := f.create(grantsURL(f.project)+"/"+grant+"/property-rules", object{"enabled": true, "condition": cond})
		trigger := flowEventSpec{Name: "自动降温", Role: "temp", Entry: "start", Version: 2, Grant: grant, Origin: "PROPERTY", Property: field(prop, "id"), Topic: "property.triggered", TypeVersion: 1, Field: "temperature", Age: 120, Cooldown: 1}
		g.eventRule(rule, trigger)
		calls := f.peer(func(object) string { return "SUCCESS" })
		// Concurrent reports carry no control target, instance or actor.
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() {
				f.devicePost("nodes/"+sources[i]+"/reports", tokens[i], climateMessage("high", now(), float64(34+i), 32), 200)
			})
		}
		wg.Wait()
		g.sweepEvents(now())
		f.count(t, "flow_event_starts where consumer_id=?", 2, rule)
		var runs, tasks [2]string
		for i := range 2 {
			if e := f.q.row("select run_id from flow_event_starts where consumer_id=? and source_id=?", rule, sources[i]).Scan(&runs[i]); e != nil {
				t.Fatal(e)
			}
			v := g.advance(runs[i])
			tasks[i] = field(findObject(items(v["nodes"]), "nodeId", "cool"), "taskId")
			if tasks[i] == "" || v["status"] != "WAITING" {
				t.Fatal(v["status"], v["nodes"])
			}
			f.count(t, "node_action_targets where task_id=?", 1, tasks[i])
			f.count(t, "node_action_targets where task_id=? and node_id=?", 1, tasks[i], targets[i][0])
		}
		if runs[0] == runs[1] || tasks[0] == tasks[1] {
			t.Fatal("mixed rooms")
		}
		stop := f.workerSlots(2)
		for i := range 2 {
			f.waitDeviceStatus(tasks[i], "SUCCESS")
		}
		stop()
		for i := range 2 {
			next := g.advance(runs[i])
			tasks[i] = lampTask(next)
			if tasks[i] == "" {
				t.Fatal(next["nodes"])
			}
			f.count(t, "node_action_targets where task_id=?", 3, tasks[i])
			for _, node := range targets[i][1:] {
				f.count(t, "node_action_targets where task_id=? and node_id=?", 1, tasks[i], node)
			}
		}
		stop = f.workerSlots(2)
		for i := range 2 {
			f.waitDeviceStatus(tasks[i], "SUCCESS")
		}
		stop()
		for _, run := range runs {
			v := g.advance(run)
			if v["status"] != "SUCCESS" {
				t.Fatal(v["nodes"])
			}
		}
		if calls.Load() != 8 {
			t.Fatal("unexpected dispatch count", calls.Load())
		}
		// A change in room 101 invalidates its automation pin only.
		replacement := f.device("ac", "新空调")
		f.link(replacement, field(f.gateway, "id"), "new-ac")
		spec.Instances[0].Bindings["ac"] = f.sceneActionBinding(replacement, "", rule)
		next := f.configureScenes(spec, 1)
		if at(next, "revisions", "101") != float64(2) || at(next, "revisions", "102") != float64(1) {
			t.Fatal(next["revisions"])
		}
		f.put(t, "update flow_event_starts set started_at=1")
		for i := range 2 {
			path := "nodes/" + sources[i] + "/reports"
			f.devicePost(path, tokens[i], climateMessage("normal", now(), 23, 30), 200)
			f.devicePost(path, tokens[i], climateMessage("high-again", now(), 35, 30), 200)
		}
		g.sweepEvents(now())
		f.count(t, "flow_event_starts where consumer_id=? and source_id=?", 1, rule, sources[0])
		f.count(t, "flow_event_starts where consumer_id=? and source_id=?", 2, rule, sources[1])
		f.count(t, "node_action_targets where node_id=?", 0, replacement)
	})
}
