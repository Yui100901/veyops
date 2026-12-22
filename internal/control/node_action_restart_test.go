package control

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/Yui100901/veyops/internal/taskworker"
)

// The test child uses the real task owner, lease and gateway. Only the
// before-send case pauses immediately after claim, before any network I/O.
type crashNodeOwner struct{ *API }

func (c crashNodeOwner) RunNodeAction(ctx context.Context, _ *taskworker.Job, _ taskworker.NodeChange) error {
	<-ctx.Done()
	return ctx.Err()
}

// Test-only crash point after the canary decision has committed but before
// the next window can be released. All sends and receipt handling are real.
type batchBoundaryOwner struct{ *API }

func (a batchBoundaryOwner) RunNodeAction(ctx context.Context, j *taskworker.Job, change taskworker.NodeChange) error {
	return a.API.RunNodeAction(ctx, j, func(ctx context.Context, fn func(*sql.Tx) error) error {
		if e := change(ctx, fn); e != nil {
			return e
		}
		var n int
		if e := a.recoveryRequest(ctx).row("select count(*) from node_action_batches where task_id=? and status='PASSED'", j.ID).Scan(&n); e != nil {
			return e
		}
		if n > 0 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
}

func TestNodeWorkerChild(t *testing.T) {
	location := os.Getenv("VEYOPS_TEST_NODE_CHILD")
	if location == "" {
		return
	}
	db, err := store.Open(t.Context(), os.Getenv("VEYOPS_TEST_NODE_DRIVER"), location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	api := New(db, false)
	api.Vault, err = secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(os.Getenv("VEYOPS_TEST_NODE_ROOT"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(raw)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	api.gateway = gatewayClient{roots: pool, dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", os.Getenv("VEYOPS_TEST_NODE_PEER"))
	}}
	queue := taskworker.NewQueue(db)
	queue.NodeActions = api
	if os.Getenv("VEYOPS_TEST_NODE_PHASE") == "before" {
		queue.NodeActions = crashNodeOwner{api}
	} else if os.Getenv("VEYOPS_TEST_NODE_PHASE") == "batch-committed" {
		queue.NodeActions = batchBoundaryOwner{api}
	}
	host := taskworker.NewHost(queue, nil, os.Getenv("VEYOPS_TEST_NODE_DATA"), 1)
	if err = host.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestNodeWorkerRestart(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, location string) {
		f := newActionFixture(t, driver, location)
		var mu sync.Mutex
		calls := map[string]int{}
		mode := map[string]string{}
		server := f.gatewayPeer(func(w http.ResponseWriter, r *http.Request) {
			var o object
			if r.URL.Path != "/actions" || json.NewDecoder(r.Body).Decode(&o) != nil {
				t.Error("bad request")
				w.WriteHeader(400)
				return
			}
			op := field(o, "operationId")
			mu.Lock()
			calls[op]++
			result := mode[op]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(object{"operationId": op, "status": result})
		})
		g := f.graph()
		cfg, _ := f.flowPermit(false)
		g.publish(actionCanvas(cfg))
		for _, phase := range []string{"before", "sent", "partial", "remaining", "batch-committed", "batch-unknown", "flow-before", "flow-sent", "flow-receipt"} {
			t.Run(phase, func(t *testing.T) {
				old := f.t
				f.t = t
				defer func() { f.t = old }()
				input := f.whole()
				input["policy"] = object{"strategy": "SEQUENTIAL", "failurePolicy": "CONTINUE"}
				if phase == "batch-committed" || phase == "batch-unknown" {
					input["policy"] = batchPolicy()
				}
				if phase == "sent" {
					input = powerAction(object{"nodeId": f.a})
				}
				var task, parent string
				if phase == "flow-before" || phase == "flow-sent" || phase == "flow-receipt" {
					run := g.run("start", phase, nil)
					task, parent = lampTask(run), field(run, "id")
					if phase == "flow-before" {
						phase = "before"
					}
					if phase == "flow-sent" {
						phase = "sent"
					}
				} else {
					task = f.submitAction(input)
				}

				a, b := f.op(task, f.a), ""
				if phase != "sent" && parent == "" {
					b = f.op(task, f.b)
				}
				mu.Lock()
				mode[a], mode[b] = "SUCCESS", "SUCCESS"
				if phase == "sent" || phase == "partial" {
					mode[a] = "ACCEPTED"
				}
				if phase == "remaining" || phase == "batch-unknown" {
					mode[b] = "ACCEPTED"
				}
				mu.Unlock()
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNodeWorkerChild$")
				child.Env = append(os.Environ(), "VEYOPS_TEST_NODE_CHILD="+location, "VEYOPS_TEST_NODE_DRIVER="+driver,
					"VEYOPS_TEST_NODE_ROOT="+base64.StdEncoding.EncodeToString(server.Certificate().Raw), "VEYOPS_TEST_NODE_PEER="+server.Listener.Addr().String(),
					"VEYOPS_TEST_NODE_DATA="+t.TempDir(), "VEYOPS_TEST_NODE_PHASE="+phase)
				if e := child.Start(); e != nil {
					t.Fatal(e)
				}
				defer func() {
					if child.ProcessState == nil {
						_ = child.Process.Kill()
						_ = child.Wait()
					}
				}()
				if phase == "before" {
					f.waitDeviceStatus(task, "RUNNING")
				} else if phase == "flow-receipt" {
					f.waitDeviceStatus(task, "SUCCESS")
				} else if phase == "batch-committed" {
					for {
						var n int
						if err := f.q.row("select count(*) from node_action_batches where task_id=? and status='PASSED'", task).Scan(&n); err != nil {
							t.Fatal(err)
						}
						if n == 1 {
							break
						}
						if ctx.Err() != nil {
							t.Fatal("did not pass canary")
						}
						time.Sleep(20 * time.Millisecond)
					}
				} else if phase == "remaining" || phase == "batch-unknown" {
					f.waitOperation(b, "ACCEPTED")
				} else {
					f.waitOperation(a, "ACCEPTED")
				}
				if e := child.Process.Kill(); e != nil {
					t.Fatal(e)
				}
				if e := child.Wait(); e == nil {
					t.Fatal("fixture exited before crash")
				}
				// Advance only the expired test leases instead of waiting a full minute.
				f.put(t, "update tasks set lease_expires_at=0 where id=?", task)
				if driver == "sqlite" {
					f.put(t, "update system_settings set updated_at=0 where key='worker:sqlite-owner'")
				}
				stop := f.workerSlots(1)
				want, unknown := "NEEDS_ATTENTION", a
				if phase == "before" || phase == "batch-committed" || phase == "flow-receipt" {
					want, unknown = "SUCCESS", ""
				}
				if phase == "remaining" || phase == "batch-unknown" {
					unknown = b
				}
				f.waitDeviceStatus(task, want)
				stop()
				if parent != "" {
					for range 2 {
						done := g.advance(parent)
						if lampTask(done) != task || done["status"] != want {
							t.Fatal(done["status"], done["nodes"])
						}
					}
					f.count(t, "node_action_targets where task_id=?", 1, task)
				}
				mu.Lock()
				sendsA, sendsB := calls[a], calls[b]
				mu.Unlock()
				if phase == "batch-unknown" {
					if sendsA != 0 || sendsB != 1 {
						t.Fatal(sendsA, sendsB)
					}
					f.count(t, "node_action_batches where task_id=? and status='PAUSED'", 1, task)
					f.count(t, "node_action_targets where task_id=? and status='CANCELLED'", 1, task)
					f.api("POST", "node-actions/"+unknown+"/resolve", object{"outcome": "SUCCESS", "note": "模拟设备已核实"}, 200)
					f.count(t, "node_action_batches where task_id=? and status='PAUSED'", 1, task)
					f.count(t, "node_action_targets where task_id=? and sent_at is null", 1, task)
					return
				}
				if sendsA != 1 || b != "" && sendsB != 1 {
					t.Fatalf("operation counts A=%d B=%d", sendsA, sendsB)
				}
				if unknown != "" {
					f.count(t, "node_action_targets where task_id=? and operation_id=? and status='NEEDS_ATTENTION'", 1, task, unknown)
					f.api("POST", "node-actions/"+unknown+"/resolve", object{"outcome": "SUCCESS", "note": "模拟设备已核实"}, 200)
					f.count(t, "tasks where id=? and status='SUCCESS'", 1, task)
				}
			})
		}
	})
}
