package control

import (
	"maps"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func checkCanvasRuntime(t *testing.T, q *request, call func(string, string, object, int) object, put func(string, ...any)) {
	t.Helper()
	server, credential, project := uuid.NewString(), uuid.NewString(), uuid.NewString()
	put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,'ssh','SSH_PASSWORD','x',?,'x','u',0,0)", credential, uuid.NewString())
	put("insert into servers(id,name,host,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'worker','127.0.0.1','fixture',?,?,0,0)", server, credential, strings.Repeat("a", 64))
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'web','web','u',0,0)", project)
	post := func(path string, body object) object { t.Helper(); return obj(call("POST", path, body, 201)["data"]) }
	input := canvasPlanInput()
	input["projectId"] = project
	input["parameters"] = []object{{"name": "RETRIES", "type": "NUMBER", "required": true}}
	nodes := items(at(input, "canvas", "nodes"))
	obj(nodes[1])["start"] = object{"execution": object{"serverIds": []string{server}}, "variables": []object{
		{"key": "MODE", "value": "dev", "allowOverride": true},
		{"key": "FIXED", "value": "fixed"},
		{"key": "OP_PARAM_RETRIES", "value": "0", "allowOverride": true},
	}}
	obj(nodes[2])["shell"] = object{"command": "printf '%s' \"$MODE\"", "timeout": 72, "continueOnFailure": true}
	plan := post("operation-plans", input)
	base := "operation-plans/" + field(plan, "id")
	params := object{"RETRIES": 3, "var:MODE": "qa ' $HOME"}
	body := object{"confirmed": true, "version": 1, "parameters": params, "serverIds": []string{server}}
	proposal := post(base+"/preview", body)
	if len(items(proposal["steps"])) != 1 || strings.Contains(encode(proposal), "qa '") {
		t.Fatal("preview", proposal)
	}
	call("POST", base+"/run", body, 409)
	for _, bad := range []object{{"var:MODE": "a"}, {"RETRIES": "wrong"}, {"RETRIES": 1, "var:FIXED": "overridden"}, {"RETRIES": 1, "var:OP_PARAM_RETRIES": "2"}} {
		invalid := maps.Clone(body)
		invalid["parameters"] = bad
		call("POST", base+"/preview", invalid, 400)
	}
	body["expectedConfigurationHash"], body["expectedTargetHash"], body["expectedPlanRevision"], body["idempotencyKey"] = proposal["configurationHash"], proposal["targetHash"], proposal["planRevision"], "canvas-confirm"
	params["var:MODE"] = "edited"
	call("POST", base+"/run", body, 409)
	params["var:MODE"] = "qa ' $HOME"
	var wg sync.WaitGroup
	taskIDs := make([]string, 3)
	for i := range taskIDs {
		wg.Go(func() { taskIDs[i] = field(post(base+"/run", body), "id") })
	}
	wg.Wait()
	if taskIDs[0] == "" || taskIDs[1] != taskIDs[0] || taskIDs[2] != taskIDs[0] {
		t.Fatal(taskIDs)
	}
	checkTask := func(task string) {
		t.Helper()
		var raw string
		if err := q.row("select payload_json from tasks where id=? and project_id=? and task_type='OPERATION_PLAN' and created_by='u'", task, project).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		payload, err := parseObject(raw)
		command := findObject(items(at(payload, "operationChain", "nodes")), "type", "COMMAND")
		vars := obj(at(payload, "canvasWorkspace", "variables"))
		if err != nil || payload["entryStartId"] != "daily" || strings.Contains(raw, "manual") || command["timeout"] != float64(72) || command["failurePolicy"] != "CONTINUE" || vars["MODE"] != params["var:MODE"] || vars["OP_PARAM_RETRIES"] != "3" || vars["VEYOPS_PROJECT_SLUG"] != "web" || vars["FIXED"] != "fixed" {
			t.Fatal(payload, err)
		}
	}
	checkTask(taskIDs[0])
	create := func(confirm bool) string {
		t.Helper()
		in := object{"name": "canvas", "kind": "OPERATION_PLAN", "sourceId": plan["id"], "sourceVersion": 1, "target": object{"serverIds": []string{server}}, "parameters": params, "timing": object{"type": "INTERVAL", "timeZone": "Asia/Shanghai", "intervalSeconds": 120}, "requireConfirmation": confirm}
		p := post("operation-schedules/preview", in)
		if encode(p["steps"]) != encode(proposal["steps"]) {
			t.Fatal("preview drift", p)
		}
		in["enabled"] = true
		in["expectedConfigurationHash"] = p["configurationHash"]
		return field(post("operation-schedules", in), "id")
	}
	auto, pending, drift, signed := create(false), create(true), create(true), create(false)
	due := now()
	put("update operation_schedules set next_run_at=? where source_id=?", due, plan["id"])
	checkForwardedSlot(t, q, signed, due)
	for range 2 {
		wg.Go(func() {
			if err := q.api.AdvanceOperationSchedules(t.Context(), due); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	verifySlot := func(id, status string) string {
		t.Helper()
		rows, err := q.rows("select * from operation_schedule_runs where schedule_id=?", id)
		if err != nil || len(rows) != 1 || rows[0]["status"] != status {
			t.Fatal(id, rows, err)
		}
		if status == "QUEUED" {
			checkTask(field(rows[0], "task_id"))
		} else if rows[0]["task_id"] != nil {
			t.Fatal(rows)
		}
		return "operation-schedules/" + id + "/runs/" + field(rows[0], "id") + "/approve"
	}
	verifySlot(auto, "QUEUED")
	verifySlot(signed, "QUEUED")
	url := verifySlot(pending, "AWAITING_CONFIRMATION")
	post(url, object{"confirmed": true})
	verifySlot(pending, "QUEUED")
	call("POST", url, object{"confirmed": true}, 409)
	url = verifySlot(drift, "AWAITING_CONFIRMATION")
	put("update projects set slug='changed' where id=?", project)
	call("POST", url, object{"confirmed": true}, 409)
	verifySlot(drift, "FAILED")
	body["idempotencyKey"] = "changed-project"
	call("POST", base+"/run", body, 409)

	plain := canvasPlanInput()
	obj(items(at(plain, "canvas", "nodes"))[1])["start"] = object{"execution": object{"serverId": uuid.NewString()}}
	call("POST", "operation-plans/"+field(post("operation-plans", plain), "id")+"/preview", object{"confirmed": true, "serverIds": []string{server}}, 400)
	plain = canvasPlanInput()
	other := obj(items(at(plain, "canvas", "nodes"))[2])
	delete(other, "shell")
	other["operation"], other["build"] = "BUILD", object{"buildCommand": "exit 90"}
	call("POST", "operation-plans/"+field(post("operation-plans", plain), "id")+"/preview", object{"confirmed": true, "serverIds": []string{server}}, 400)
}

func TestCanvasCommands(t *testing.T) {
	// Reverse a real editor canvas, retaining its case labels, default and end.
	original := object{"nodes": []any{
		object{"id": "begin", "name": "start", "type": "START"},
		object{"id": "os", "name": "route", "type": "CONDITION", "fact": "PACKAGE_MANAGER"},
		object{"id": "first", "name": "first", "type": "COMMAND", "command": "echo selected"},
		object{"id": "second", "name": "second", "type": "COMMAND", "command": "exit 2"},
		object{"id": "end", "name": "end", "type": "END"},
	}, "edges": []any{
		object{"from": "begin", "to": "os"},
		object{"from": "os", "to": "first", "when": "apt-get"},
		object{"from": "os", "to": "second"},
		object{"from": "first", "to": "end"},
		object{"from": "second", "to": "end"},
	}}
	flow, err := selectedPlanFlow(object{"canvas": planCanvas(original, nil)})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := canvasCommands(flow, nil)
	if err != nil || at(findObject(items(chain["nodes"]), "id", "os"), "fact") != "PACKAGE_MANAGER" || at(findObject(items(chain["edges"]), "to", "first"), "when") != "apt-get" || at(findObject(items(chain["edges"]), "to", "second"), "when") != nil {
		t.Fatal(err, chain)
	}
	condition := findObject(items(flow["nodes"]), "id", "os")
	branch := obj(condition["branch"])
	delete(branch, "targetFact")
	branch["parameterKey"] = "METHOD"
	if _, err = canvasCommands(flow, nil); err == nil {
		t.Fatal("missing decision accepted")
	}
	if chain, err = canvasCommands(flow, object{"METHOD": "apt-get"}); err != nil || at(findObject(items(chain["nodes"]), "id", "os"), "value") != "apt-get" {
		t.Fatal(chain, err)
	}
	flow["edges"] = append(items(flow["edges"]), object{"from": "begin", "to": "second"})
	if _, err = canvasCommands(flow, object{"METHOD": "apt-get"}); err == nil {
		t.Fatal("silently serialized a fork")
	}
}
