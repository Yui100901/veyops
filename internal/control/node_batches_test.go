package control

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func batchPolicy() object {
	return object{"strategy": "BATCHED", "batchSize": 5, "successPercent": 80, "canary": true, "maxParallel": 2, "failurePolicy": "CONTINUE"}
}

func (f *actionFixture) batchRoom() ([]string, object) {
	ids := []string{f.b, f.a}
	for i := 2; i < 11; i++ {
		name := fmt.Sprintf("bulb-%02d", i)
		id := f.device("plug", name)
		f.link(id, field(f.gateway, "id"), name)
		ids = append(ids, id)
	}
	g := f.group("灯组", ids...)
	input := powerAction(object{"groupId": g["id"]})
	input["policy"] = batchPolicy()
	return ids, input
}

func TestDeviceBatches(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		ids, input := f.batchRoom()
		for _, patch := range []object{{"maxParallel": 11}, {"successPercent": 0}, {"successPercent": 101}, {"batchSize": 0}, {"batchSize": 101}, {"canary": "1"}, {"strategy": "PARALLEL"}} {
			policy := batchPolicy()
			for k, v := range patch {
				policy[k] = v
			}
			input["policy"] = policy
			f.api("POST", nodePreviewPath, input, 400)
		}
		for _, tc := range []struct {
			mode             string
			failed           []int
			calls            int
			status, decision string
		}{
			{"canary", []int{0}, 1, "FAILED", "STOPPED"},
			{"allow", []int{1}, 11, "PARTIAL_FAILED", "PASSED"},
			{"low", []int{1, 2}, 6, "PARTIAL_FAILED", "STOPPED"},
			{"stop", []int{1}, 3, "PARTIAL_FAILED", "STOPPED"},
			{"all", nil, 11, "SUCCESS", "PASSED"},
			{"unknown", nil, 6, "NEEDS_ATTENTION", "PAUSED"},
		} {
			policy := batchPolicy()
			if tc.mode == "stop" {
				policy["failurePolicy"] = "STOP"
			}
			input["policy"] = policy
			preview := f.previewAction(input)
			ranges := items(preview["batches"])
			if len(ranges) != 3 || at(ranges[0], "canary") != true || at(ranges[1], "size") != float64(5) || at(ranges[2], "first") != float64(7) {
				t.Fatal(ranges)
			}
			task := field(f.create(nodeExecutePath, confirmAction(preview)), "taskId")
			var active, peak atomic.Int32
			calls := f.peer(func(m object) string {
				live := active.Add(1)
				defer active.Add(-1)
				for v := peak.Load(); live > v && !peak.CompareAndSwap(v, live); v = peak.Load() {
				}
				pos := slices.Index(ids, field(m, "nodeId"))
				if pos == 0 && live > 1 {
					t.Error("overlapping canary")
				}
				if pos > 0 {
					if tc.mode == "stop" && pos != 1 {
						time.Sleep(160 * time.Millisecond)
					} else {
						time.Sleep(40 * time.Millisecond)
					}
				}
				if tc.mode == "unknown" && pos == 5 {
					return "MISMATCH"
				}
				if slices.Contains(tc.failed, pos) {
					return "FAILED"
				}
				return "SUCCESS"
			})
			stop := f.worker()
			detail := f.waitDeviceStatus(task, tc.status)
			stop()
			if tc.mode != "stop" && int(calls.Load()) != tc.calls || tc.mode == "stop" && (calls.Load() > 3 || calls.Load() < 2) || peak.Load() > 2 || tc.mode == "all" && peak.Load() != 2 {
				t.Fatalf("%s calls=%d peak=%d", tc.mode, calls.Load(), peak.Load())
			}
			batches := items(detail["nodeBatches"])
			idx := 1
			if tc.mode == "canary" {
				idx = 0
			}
			if len(batches) != 3 || at(batches[idx], "status") != tc.decision {
				t.Fatal(tc.mode, batches)
			}
			f.count(t, "audit_logs where resource_id=? and action='node.action.batch.decided'", 3, task)
			if tc.mode == "allow" || tc.mode == "unknown" {
				if at(batches[1], "successful") != float64(4) {
					t.Fatal(batches)
				}
			}
			f.count(t, "node_action_targets where task_id=? and sent_at is null and status='CANCELLED'", 11-int(calls.Load()), task)
			if tc.mode == "unknown" {
				f.api("POST", retryPreviewPath, retryIDs(task, ids[5]), 409)
				f.api("POST", retryPreviewPath, retryIDs(task, ids[0]), 409)
			}
		}
	})
}

func TestBatchGuard(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		root := f.token
		op := f.grantAccount("operator", "OPERATOR", f.project)
		terms := manualGrant("operator", f.a)
		terms.Ref = newResourceRef("NODE_GROUP", field(f.rack, "id"))
		path := f.issueProjectGrant(f.project, terms)
		input := f.whole()
		input["policy"] = batchPolicy()
		f.token = op
		id := f.grantAction(path, input)
		f.token = root
		calls := f.peer(func(o object) string { return "ACCEPTED" })
		stop := f.worker()
		f.waitOperation(f.op(id, f.b), "ACCEPTED")
		f.api("POST", path+"/revoke", object{"expectedRevision": 1}, 200)
		f.devicePost("node-actions/"+f.op(id, f.b)+"/receipt", f.gb, f.callback(f.b, "SUCCESS"), 200)
		f.waitDeviceStatus(id, "PARTIAL_FAILED")
		stop()
		f.count(t, "node_action_batches where task_id=? and sequence=2 and status='STOPPED' and started_at is null", 1, id)
		f.count(t, "node_action_targets where task_id=? and node_id=? and status='CANCELLED' and sent_at is null", 1, id, f.a)
		if calls.Load() != 1 {
			t.Fatal("sent to revoked batch", calls.Load())
		}

		id = f.submitAction(input)
		stop = f.worker()
		f.waitOperation(f.op(id, f.b), "ACCEPTED")
		f.create("tasks/"+id+"/cancel", object{})
		f.waitDeviceStatus(id, "NEEDS_ATTENTION")
		stop()
		f.count(t, "node_action_batches where task_id=? and sequence=2 and status='CANCELLED'", 1, id)
		if calls.Load() != 2 {
			t.Fatal("sent after cancel", calls.Load())
		}
	})
}
