package control

import (
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func (f *nodeFixture) autoPlan(group string, confirm bool) (string, object) {
	f.t.Helper()
	plan := f.create("operation-plans", object{"name": "服务器巡检", "steps": []object{{"name": "检查", "command": "true"}}})
	in := object{"name": "每晚巡检", "kind": "OPERATION_PLAN", "sourceId": plan["id"], "sourceVersion": 1,
		"target": object{"groupIds": []string{group}}, "timing": object{"type": "INTERVAL", "timeZone": "UTC", "intervalSeconds": 120}, "requireConfirmation": confirm}
	preview := f.create("operation-schedules/preview", in)
	create := maps.Clone(in)
	create["expectedConfigurationHash"], create["enabled"] = preview["configurationHash"], true
	return field(f.create("operation-schedules", create), "id"), in
}
func (f *nodeFixture) impact(path string, change object) object {
	f.t.Helper()
	p := obj(f.api("POST", path+"/impact", change, 200))
	if len(field(p, "impactHash")) != 64 || strings.Contains(encode(p), "ssh-token") {
		f.t.Fatal(p)
	}
	return p
}
func TestNodeImpactReview(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		sensor := f.device("sensor", "库房")
		group := field(f.group("巡检", f.server), "id")
		path := "node-groups/" + group
		schedule, input := f.autoPlan(group, true)
		tick := now()
		f.put(t, "update operation_schedules set next_run_at=? where id=?", tick, schedule)
		if e := f.q.api.AdvanceOperationSchedules(t.Context(), tick); e != nil {
			t.Fatal(e)
		}
		f.count(t, "operation_schedule_runs where status='AWAITING_CONFIRMATION'", 1)
		baseline := object{"groupId": group, "version": 1, "groupName": "巡检", "intervalMinutes": 20, "referenceServerId": f.server, "fields": []string{"kernel"}}
		f.put(t, "insert into configuration_baselines(group_id,version,current_version,baseline_json,interval_minutes,next_at) values(?,1,1,?,20,?)", group, encode(baseline), tick)
		report := encode(object{"baselineVersion": 1, "members": []string{f.server}})
		f.put(t, "insert into configuration_inspections(id,group_id,created_at,summary_json,report_json) values(?,?,0,'{}',?)", uuid.NewString(), group, report)
		scope := object{"scopeType": "GROUP", "scopeId": group}
		window := f.create("maintenance-windows/preview", scope)
		scope["revision"], scope["startsAt"], scope["endsAt"], scope["reason"] = window["revision"], tick, tick+600000, "测试"
		f.create("maintenance-windows", scope)
		selected := object{"groupIds": []string{group}}
		cmd := f.create("commands/preview", selected)
		selected["command"], selected["confirmed"], selected["expectedTargetHash"] = "true", true, cmd["targetHash"]
		f.create("commands/execute", selected)
		change := object{"name": "巡检", "expectedRevision": 1, "nodeIds": []string{f.server, sensor}}
		prior := f.impact(path, change)
		env, _ := f.legacyGroupReference(group)
		f.api("PATCH", path+"?impactHash="+field(prior, "impactHash"), change, 409)
		p := f.impact(path, change)
		if p["confirmationRequired"] != true || len(items(p["projects"])) < 2 || len(items(p["frozen"])) < 3 || at(items(p["schedules"])[0], "willPause") != true || at(items(p["groups"])[0], "after", "composition") != "MIXED" {
			t.Fatal(p)
		}
		f.put(t, "update environments set updated_at=updated_at+1 where id=?", env)
		f.api("PATCH", path+"?impactHash="+field(p, "impactHash"), change, 409)
		f.api("PATCH", path, change, 409)
		f.count(t, "audit_logs where action='node-group.update'", 0)
		f.count(t, "operation_schedules where status='ENABLED' and revision=1", 1)
		f.count(t, "configuration_baselines where interval_minutes=20", 1)
		f.count(t, "node_group_members", 1)
		p = f.impact(path, change)
		f.patch(path+"?impactHash="+field(p, "impactHash"), change)
		f.count(t, "operation_schedules where status='PAUSED' and status_reason like '%非服务器%' and next_run_at is null", 1)
		f.count(t, "operation_schedule_runs where status='SKIPPED'", 1)
		f.count(t, "configuration_baselines where next_at is null and interval_minutes is null and baseline_json like '%pausedReason%'", 1)
		if e := f.q.api.AdvanceOperationSchedules(t.Context(), tick+120000); e != nil {
			t.Fatal(e)
		}
		if e := f.q.api.SampleDueConfigurations(t.Context(), tick+120000); e != nil {
			t.Fatal(e)
		}
		f.count(t, "tasks", 1)
		f.count(t, "configuration_inspections", 1)
		run := "operation-schedules/" + schedule
		f.api("POST", run+"/preview", input, 400)
		cadence := "configuration-inspections/baselines/" + group + "/schedule"
		args := object{"expectedVersion": 1, "expectedIntervalMinutes": nil, "intervalMinutes": 20}
		f.api("POST", cadence+"/preview", args, 400)
		remove := "nodes/" + sensor
		preview := obj(f.api("POST", remove+"/remove-preview?expectedRevision=1", nil, 200))
		f.api("DELETE", remove+"?expectedRevision=1", nil, 409)
		f.api("DELETE", remove+"?expectedRevision=1&impactHash="+field(preview, "impactHash"), nil, 200)
		f.count(t, "operation_schedules where status='PAUSED'", 1)
		f.count(t, "configuration_baselines where next_at is null", 1)
		f.count(t, "maintenance_window_servers where server_id=?", 1, f.server)
		f.count(t, "configuration_inspections where report_json=?", 1, report)
		f.count(t, "task_targets where server_id=?", 1, f.server)
		f.api("PATCH", cadence, args, 409)
		review := obj(f.api("POST", cadence+"/preview", args, 200))
		args["expectedTargetHash"] = review["targetHash"]
		f.patch(cadence, args)
		f.count(t, "configuration_baselines where interval_minutes=20 and next_at is not null", 1)
		review = f.create(run+"/preview", input)
		f.create(run+"/enable", object{"expectedConfigurationHash": review["configurationHash"]})
		f.count(t, "operation_schedules where status='ENABLED' and revision=3", 1)
		for _, key := range []string{"schedule.pause", "configuration.baseline.pause", "schedule.resume", "configuration.baseline.resume"} {
			f.count(t, "audit_logs where action=?", 1, key)
		}
	})
}

func TestNodeImpactCapability(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		group := field(f.group("Web", f.server), "id")
		plan, _ := f.autoPlan(group, false)
		path := "nodes/" + f.server
		edit := object{"expectedRevision": 1, "bindings": []object{{"id": "server.exec", "version": 1, "enabled": false}}}
		p := f.impact(path, edit)
		if len(items(at(items(p["groups"])[0], "after", "commonActions"))) != 0 || len(items(p["schedules"])) != 1 {
			t.Fatal(p)
		}
		f.api("PATCH", path, edit, 409)
		f.put(t, "update operation_schedules set revision=revision+1 where id=?", plan)
		f.api("PATCH", path+"?impactHash="+field(p, "impactHash"), edit, 409)
		p = f.impact(path, edit)
		f.patch(path+"?impactHash="+field(p, "impactHash"), edit)
		f.count(t, "operation_schedules where status='PAUSED'", 1)
		f.count(t, "tasks", 0)
	})
}

func TestNodeImpactTriggerRace(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newNodeFixture(t, driver, location)
		f.seedDefinitions()
		sensor := f.device("sensor", "温湿度")
		second := uuid.NewString()
		f.put(t, `insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at)
 select ?,'02','127.0.0.2',username,credential_id,host_key_fingerprint,0,0 from servers where id=?`, second, f.server)
		group := field(f.group("双机", second, f.server), "id")
		path := "node-groups/" + group
		plan, _ := f.autoPlan(group, false)
		reorder := object{"name": "双机", "expectedRevision": 1, "nodeIds": []string{f.server, second}}
		if a := f.impact(path, reorder); at(items(a["groups"])[0], "reordered") != true {
			t.Fatal(a)
		}
		due := now()
		f.put(t, "update operation_schedules set next_run_at=? where id=?", due, plan)
		edit := object{"name": "混合", "expectedRevision": 1, "nodeIds": []string{sensor, f.server}}
		preview := f.impact(path, edit)
		var wg sync.WaitGroup
		var status int
		var err error
		wg.Go(func() { err = f.q.api.AdvanceOperationSchedules(t.Context(), due) })
		wg.Go(func() { status = f.call(t, "PATCH", path+"?impactHash="+field(preview, "impactHash"), edit, nil).Code })
		wg.Wait()
		if err != nil || status != 200 && status != 409 {
			t.Fatalf("status %d, trigger: %v", status, err)
		}
		if status == 409 {
			f.patch(path+"?impactHash="+field(f.impact(path, edit), "impactHash"), edit)
		}
		f.count(t, "operation_schedules where status='PAUSED'", 1)
		if err = f.q.api.AdvanceOperationSchedules(t.Context(), due+120000); err != nil {
			t.Fatal(err)
		}
		rows, e := f.q.rows("select id,payload_json from tasks")
		if e != nil || len(rows) > 1 {
			t.Fatal(e, rows)
		}
		for _, r := range rows {
			f.count(t, "task_targets where task_id=?", 2, r["id"])
			payload, e := parseObject(r["payload_json"])
			if e != nil || len(items(payload["targets"])) != 2 || strings.Contains(encode(payload), sensor) {
				t.Fatal(e, payload)
			}
		}
	})
}
