package control

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/graphadvance"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// Run production graph programs via isolated loopback SSH hosts and the
// normal API. Each server has a different host key and home directory.
type pilotGraph struct {
	*ruleFixture
	flow  object
	logs  string
	homes map[string]string
}

func newPilotGraph(t *testing.T, driver, location string) *pilotGraph {
	t.Helper()
	for _, tool := range []string{"/bin/sh", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " required for optional graph extensions")
		}
	}
	f := newRuleFixture(t, driver, location)
	a := f.q.api
	a.GraphRunner = graphadvance.New(a.Database)
	r := chi.NewRouter()
	modules, _ := Modules("*")
	a.Register(r, modules, "test")
	f.router = r
	f.base = "projects/" + f.project + "/execution-graph/"
	p := &pilotGraph{ruleFixture: f, flow: obj(items(f.def["flows"])[0]), logs: t.TempDir(), homes: map[string]string{}}
	t.Setenv("DATA_DIR", p.logs)
	p.host(t, f.server)
	return p
}

func (p *pilotGraph) host(t *testing.T, id string) {
	t.Helper()
	home, password := t.TempDir(), uuid.NewString()
	port, fingerprint := graphCheckoutHost(t, home, password)
	c, err := p.q.api.Vault.Seal(map[string]string{"password": password})
	if err != nil {
		t.Fatal(err)
	}
	p.homes[id] = home
	if id == p.server {
		p.put(t, "update credentials set ciphertext=?,nonce=?,auth_tag=? where name='test'", c.Ciphertext, c.Nonce, c.Tag)
		p.put(t, "update servers set username='deploy',port=?,host_key_fingerprint=?,automatic_execution_credential_nonce=? where id=?", port, fingerprint, c.Nonce, id)
		return
	}
	cred := uuid.NewString()
	p.put(t, "insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,'SSH_PASSWORD',?,?,?,'u',0,0)", cred, cred, c.Ciphertext, c.Nonce, c.Tag)
	p.put(t, "insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,automatic_execution_credential_nonce,created_at,updated_at) values(?,?,'127.0.0.1',?,'deploy',?,?,?,0,0)", id, id, port, cred, fingerprint, c.Nonce)
}

func (p *pilotGraph) worker(t *testing.T) {
	t.Helper()
	a := p.q.api
	queue := taskworker.NewQueue(a.Database)
	queue.GraphCommands = true
	worker := taskworker.NewHost(queue, taskworker.SSH(queue, a.Vault), p.logs, 4)
	worker.ConfigureFiles(a.Vault)
	a.GraphRunner.Guard, a.GraphRunner.Wake = queue.CheckOwner, worker.Wake
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	until := time.Now().Add(10 * time.Second)
	for !worker.State().Ready {
		if time.Now().After(until) {
			t.Fatal("worker not ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (p *pilotGraph) publish(t *testing.T) {
	t.Helper()
	p.put(t, "update execution_graph_versions set definition_json=? where graph_id=?", encode(p.def), p.project)
	p.put(t, "update execution_graphs set draft_json=? where id=?", encode(p.def), p.project)
}

func (p *pilotGraph) run(t *testing.T, want string) object {
	t.Helper()
	p.publish(t)
	start := p.post(t, "flows/start/run-defaults", object{"version": 1, "idempotencyKey": uuid.NewString()}, 201)
	return p.wait(t, start, want)
}

func (p *pilotGraph) wait(t *testing.T, start object, want string) object {
	t.Helper()
	id := field(start, "runId")
	if id == "" {
		id = field(start, "id")
	}
	if id == "" {
		t.Fatal(start)
	}
	until := time.Now().Add(35 * time.Second)
	for time.Now().Before(until) {
		if err := p.q.api.GraphRunner.Advance(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		var status string
		if err := p.q.row("select status from execution_flow_runs where id=?", id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if terminalTask(status) {
			if status != want {
				steps, _ := p.q.rows("select n.node_id,n.status,n.log,s.step_key,s.status,s.result_json from execution_node_runs n left join task_steps s on s.task_id=n.task_id where n.run_id=?", id)
				t.Fatalf("want %s got %s %+v", want, status, steps)
			}
			return ruleResponse(t, p.call(t, "GET", p.base+"runs/"+id, nil, nil), 200)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("pilot run timed out", id)
	return nil
}
