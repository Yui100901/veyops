package control

import (
	"context"
	"crypto/x509"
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
		for _, phase := range []string{"before", "sent", "partial", "remaining"} {
			t.Run(phase, func(t *testing.T) {
				old := f.t
				f.t = t
				defer func() { f.t = old }()
				input := f.whole()
				input["policy"] = object{"strategy": "SEQUENTIAL", "failurePolicy": "CONTINUE"}
				if phase == "sent" {
					input = powerAction(object{"nodeId": f.a})
				}
				task := f.submitAction(input)
				a, b := f.op(task, f.a), ""
				if phase != "sent" {
					b = f.op(task, f.b)
				}
				mu.Lock()
				mode[a], mode[b] = "SUCCESS", "SUCCESS"
				if phase == "sent" || phase == "partial" {
					mode[a] = "ACCEPTED"
				}
				if phase == "remaining" {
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
				} else if phase == "remaining" {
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
				stop := f.worker()
				want, unknown := "NEEDS_ATTENTION", a
				if phase == "before" {
					want, unknown = "SUCCESS", ""
				}
				if phase == "remaining" {
					unknown = b
				}
				f.waitDeviceStatus(task, want)
				stop()
				mu.Lock()
				sendsA, sendsB := calls[a], calls[b]
				mu.Unlock()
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
