package control

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const retryPreviewPath = "node-actions/retry-preview"

func retryIDs(task string, ids ...string) object {
	return object{"sourceTaskId": task, "nodeIds": append([]string{}, ids...)}
}

func TestNodeRetrySelection(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		task := f.submitAction(f.whole())
		retry := retryIDs(task, f.b)
		f.api("POST", retryPreviewPath, retry, 409)
		var fixed atomic.Bool
		calls := f.peer(func(o object) string {
			if o["nodeId"] == f.a || fixed.Load() {
				return "SUCCESS"
			}
			return "FAILED"
		})
		defer f.worker()()
		first := f.waitDeviceStatus(task, "PARTIAL_FAILED")
		results := items(first["nodeTargets"])
		if at(results[0], "canRetry") != true || at(results[1], "canRetry") != nil {
			t.Fatal(results)
		}
		c := f.device("plug", "新成员")
		f.patch("node-groups/"+field(f.rack, "id"), object{"expectedRevision": 1, "name": "新名称", "nodeIds": []string{c, f.a}})
		for _, o := range []object{retryIDs(task), retryIDs(task, f.b, f.b), {"sourceTaskId": task, "nodeIds": []string{f.b}, "parameters": object{"on": false}}, {"sourceTaskId": task, "nodeIds": []string{f.b}, "groupId": f.rack["id"]}} {
			f.api("POST", retryPreviewPath, o, 400)
		}
		for _, ids := range [][]string{{c}, {f.a}, {f.b, f.a}, {f.b, c}, {f.server}} {
			f.api("POST", retryPreviewPath, retryIDs(task, ids...), 409)
		}
		preview := obj(f.api("POST", retryPreviewPath, retry, 200))
		if at(preview, "source", "name") != "机柜供电" || preview["sourceTaskId"] != task || preview["count"] != float64(1) || at(items(preview["members"])[0], "id") != f.b || at(preview, "parameters", "on") != true {
			t.Fatal(preview)
		}
		other := obj(f.api("POST", retryPreviewPath, retry, 200))
		if got := f.api("POST", "node-actions/confirmation", confirmAction(other), 200); at(got, "taskId") != nil {
			t.Fatal(got)
		}
		f.count(t, "tasks", 1)
		fixed.Store(true)
		// Different confirmations of independently valid previews must not fork a retry.
		var wg sync.WaitGroup
		type result struct {
			status int
			job    string
			req    object
		}
		responses := make(chan result, 2)
		for _, p := range []object{preview, other} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req := confirmAction(p)
				w := f.call(t, "POST", nodeExecutePath, req, nil)
				var v object
				if json.Unmarshal(w.Body.Bytes(), &v) != nil {
					t.Error("malformed response")
				}
				responses <- result{w.Code, field(obj(v["data"]), "taskId"), req}
			}()
		}
		wg.Wait()
		close(responses)
		var ok result
		for r := range responses {
			if r.status == 201 && ok.job == "" {
				ok = r
			} else if r.status != 409 {
				t.Fatal(r)
			}
		}
		if ok.job == "" || f.create(nodeExecutePath, ok.req)["taskId"] != ok.job {
			t.Fatal("lost idempotent replay")
		}
		if got := f.api("POST", "node-actions/confirmation", ok.req, 200); at(got, "taskId") != ok.job {
			t.Fatal(got)
		}
		f.api("POST", "node-actions/confirmation", confirmAction(object{"previewId": ok.req["previewId"]}), 409)
		done := f.waitDeviceStatus(ok.job, "SUCCESS")
		if done["sourceTaskId"] != task || at(done, "nodeAction", "source", "name") != "机柜供电" || len(items(done["nodeTargets"])) != 1 || at(items(done["nodeTargets"])[0], "nodeId") != f.b || calls.Load() != 3 {
			t.Fatal(done, calls.Load())
		}
		if f.op(task, f.b) == f.op(ok.job, f.b) {
			t.Fatal("operation ID reused")
		}
		original := items(f.get("tasks/" + task)["nodeTargets"])[0]
		if at(original, "retryTaskId") != ok.job || at(original, "canRetry") != nil {
			t.Fatal(original)
		}
		f.api("POST", retryPreviewPath, retry, 409)
		f.count(t, "tasks", 2)
		f.count(t, "node_action_targets where node_id=?", 0, c)
		f.count(t, "audit_logs where action='node.action.retry'", 1)
		f.count(t, "tasks where payload_json like ?", 0, "%enabled%")
	})
}

func TestNodeRetryResolution(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		task := f.submitAction(f.whole())
		f.peer(func(o object) string {
			if o["nodeId"] == f.a {
				return "OFFLINE"
			}
			return "FAILED"
		})
		stop := f.worker()
		f.waitDeviceStatus(task, "NEEDS_ATTENTION")
		stop()
		retry := retryIDs(task, f.a, f.b)
		f.api("POST", retryPreviewPath, retry, 409)
		f.api("POST", retryPreviewPath, retryIDs(task, f.a), 409)
		f.api("POST", "node-actions/"+f.op(task, f.a)+"/resolve", object{"outcome": "FAILED", "note": "现场核对未动作"}, 200)
		p := obj(f.api("POST", retryPreviewPath, retry, 200))
		if at(items(p["members"])[0], "id") != f.b || at(items(p["members"])[1], "id") != f.a {
			t.Fatal(p)
		}
		f.put(t, "update users set role='OPERATOR' where id='u'")
		f.api("POST", nodeExecutePath, confirmAction(p), 409)
		f.api("POST", retryPreviewPath, retry, 200)
		f.put(t, "insert into users(id,username,password_hash,role,created_at,updated_at) values('other','other','x','OPERATOR',0,0)")
		f.put(t, "update tasks set created_by='other' where id=?", task)
		f.api("POST", retryPreviewPath, retry, 403)
		if at(items(f.get("tasks/" + task)["nodeTargets"])[0], "canRetry") != nil {
			t.Fatal("retry offered to different operator")
		}
		f.put(t, "update users set role='ADMIN' where id='u'")
		p = obj(f.api("POST", retryPreviewPath, retry, 200))
		f.link(f.b, field(f.registerGateway("新设备"), "id"), "socket-B")
		f.api("POST", nodeExecutePath, confirmAction(p), 409)
		f.api("POST", retryPreviewPath, retry, 409)
		f.count(t, "tasks", 1)
		f.count(t, "node_action_targets where retry_task_id is not null", 0)
	})
}

func TestNodeActionRoleMatrix(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		reports := "nodes/" + f.s + "/reports"
		token := f.identity(f.s, "climate.report", "REPORT", "ISSUE")
		f.devicePost(reports, token, climateMessage("signed", now()-500, 23.6, 48), 200)
		id := f.submitAction(f.whole())
		read := []string{"nodes", "nodes/" + f.a, "node-groups", "node-groups/" + field(f.rack, "id"), reports, "tasks/" + id, "tasks/" + id + "/targets", "tasks/center"}
		preview := confirmAction(f.previewAction(f.whole()))
		for _, role := range []string{"ADMIN", "OPERATOR", "VIEWER", "SCOPED"} {
			if role == "SCOPED" {
				f.put(t, "update users set role='OPERATOR' where id='u'")
				f.put(t, "insert into system_settings(key,value_json,updated_at) values(?,?,0)", resourceUserPrefix+"u", encode(resourceScope{Restricted: true, Revision: "r1", RunEnvironmentIDs: []string{"env"}}))
			} else {
				f.put(t, "update users set role=? where id='u'", role)
			}
			for _, path := range read {
				want := 200
				if role == "SCOPED" {
					want = 403
				}
				result := f.api("GET", path, nil, want)
				for _, v := range []string{f.ga, token, testGatewaySecret, "parametersSealed"} {
					if strings.Contains(encode(result), v) {
						t.Fatal("credentials leaked", role, path)
					}
				}
				if want == 403 && (strings.Contains(encode(result), "机柜") || strings.Contains(encode(result), f.a) || at(result, "details") != nil) {
					t.Fatal(path, result)
				}
			}
			if role == "VIEWER" || role == "SCOPED" {
				for path, o := range map[string]object{nodePreviewPath: f.whole(), nodeExecutePath: preview, "node-actions/confirmation": preview, retryPreviewPath: retryIDs(id, f.a), "tasks/" + id + "/cancel": {}, "node-actions/" + f.op(id, f.a) + "/resolve": {"outcome": "FAILED", "note": "无权限"}} {
					denied := f.api("POST", path, o, 403)
					if strings.Contains(encode(denied), "机柜") || strings.Contains(encode(denied), f.a) || at(denied, "details") != nil {
						t.Fatal(path, denied)
					}
				}
			} else {
				f.submitAction(powerAction(object{"nodeId": f.a}))
			}
		}
		f.count(t, "tasks", 3)
		f.count(t, "node_action_targets where status='PENDING'", 4)
		f.count(t, "audit_logs where action='node.access.denied' and details_json like '%node-actions/retry-preview%'", 2)
		f.count(t, "audit_logs where details_json like ? or details_json like ?", 0, "%"+token+"%", "%"+testGatewaySecret+"%")
	})
}

func TestNodeRetryConflictingSuccess(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		task := f.submitAction(powerAction(object{"nodeId": f.a}))
		calls := f.peer(func(o object) string { return "FAILED" })
		defer f.worker()()
		f.waitDeviceStatus(task, "FAILED")
		retry := retryIDs(task, f.a)
		p := obj(f.api("POST", retryPreviewPath, retry, 200))
		path := "tasks/" + task + "/targets"
		if at(items(f.api("GET", path, nil, 200))[0], "canRetry") != true {
			t.Fatal("missing retry")
		}
		f.devicePost("node-actions/"+f.op(task, f.a)+"/receipt", f.ga, f.callback(f.a, "SUCCESS"), 409)
		f.api("POST", nodeExecutePath, confirmAction(p), 409)
		f.api("POST", retryPreviewPath, retry, 409)
		original := items(f.api("GET", path, nil, 200))[0]
		if at(original, "canRetry") != nil || at(original, "status") != "FAILED" || len(items(at(original, "receipts"))) != 2 || calls.Load() != 1 {
			t.Fatal(original)
		}
		f.count(t, "tasks", 1)
	})
}
