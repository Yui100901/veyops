package control

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/hostsnapshot"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/configfile"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func authenticatedProbe(t *testing.T, q *request, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	const pw = "probe-password-fixture"
	cfg := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, value []byte) (*ssh.Permissions, error) {
		if meta.User() == "ops" && string(value) == pw {
			return nil, nil
		}
		return nil, errors.New("denied")
	}}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var liveUnitDenied atomic.Bool
	var logReads, kernelRevision atomic.Int32
	kernelRevision.Store(1)
	cfg.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var clients sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			clients.Go(func() {
				defer conn.Close()
				c, chans, reqs, e := ssh.NewServerConn(conn, cfg)
				if e != nil {
					return
				}
				defer c.Close()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					if ch.ChannelType() != "session" {
						ch.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					session, reqs, e := ch.Accept()
					if e != nil {
						return
					}
					for req := range reqs {
						if serveImpactUnit(req, session, &liveUnitDenied) || serveJournalFixture(req, session, &logReads) {
							break
						}
						var payload struct{ Command string }
						if req.Type != "exec" || ssh.Unmarshal(req.Payload, &payload) != nil || (payload.Command != agentInspectionScript && payload.Command != inventoryUnits && payload.Command != serverProbe && payload.Command != configfile.Command && payload.Command != snapshotCommand && payload.Command != linuxMetricCommand && payload.Command != linuxConfigurationProbe) {
							req.Reply(false, nil)
							continue
						}
						req.Reply(true, nil)
						if payload.Command == agentInspectionScript {
							fmt.Fprintf(session, "os=debian\nuid=0\nnodeVersion=v22.7.4\npassword=%s\nprobeComplete=1\n", pw)
						} else if payload.Command == inventoryUnits {
							fmt.Fprintln(session, "example.service loaded active running example\nVEYOPS_UNIT_FILES\nexample.service enabled enabled")
						} else if payload.Command == linuxConfigurationProbe {
							fmt.Fprintf(session, "kernel=6.%d\narchitecture=x86_64\n", kernelRevision.Load())
						} else if payload.Command == linuxMetricCommand {
							io.WriteString(session, hostSampleFixture)
						} else if payload.Command == snapshotCommand {
							in, err := io.ReadAll(session)
							if err != nil || string(in) != hostsnapshot.Probe {
								t.Error("unexpected snapshot input")
								return
							}
							io.WriteString(session, `{"intervalMs":450,"cpu":[],"rss":[],"ports":[{"protocol":"tcp","address":"127.0.0.1","port":8080,"owner":null}],"notes":[]}`)
						} else if payload.Command == configfile.Command {
							var read struct {
								Action         string
								IncludeContent bool
							}
							if err := json.NewDecoder(session).Decode(&read); err != nil || read.Action != "read" {
								t.Error("invalid read request", err)
								return
							}
							json.NewEncoder(session).Encode(object{"state": "MISSING", "token": fileSum("fixture missing")})
						} else {
							fmt.Fprintf(session, "Linux\nVEYOPS_OS=\"Linux Fixture\"\nVEYOPS_LOAD=1 2 3\nVEYOPS_MEM=100 42\nVEYOPS_DISK=200 10\n%s", pw)
						}
						session.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
						session.Close()
						break
					}
				}
			})
		}
	}()
	defer func() { listener.Close(); <-done; clients.Wait() }()
	// Fixed output of the original Node CredentialsService AES-256-GCM
	// format (zeroed fixture key, 12 bytes of 0x21, UTF-8 JSON).
	// Insert the persisted row directly so Go never seals the value it tests.
	cid := uuid.NewString()
	const ciphertext = "AcUcLefz5QO3EX8pLE709eZyHb+dMk7sccm358/j1ECU8SYHPQ=="
	if _, err := q.exec("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) select ?,'ssh-check','SSH_PASSWORD',?,'ISEhISEhISEhISEh','2jkIcwGGR2mPEjI/tnjtxQ==',id,0,0 from users where username='root'", cid, ciphertext); err != nil {
		t.Fatal(err)
	}
	host := object{"host": "127.0.0.1", "port": listener.Addr().(*net.TCPAddr).Port}
	offer := data(call("POST", "servers/host-key/probe", host, 201))
	server := data(call("POST", "servers", object{"name": "local-probe", "host": host["host"], "port": host["port"], "username": "ops", "credentialId": cid, "hostKeyAcceptanceToken": offer["acceptanceToken"]}, 201))
	id := field(server, "id")
	targets, err := q.sshTargets([]string{id})
	if err != nil {
		t.Fatal(err)
	}
	inspection := q.inspectAgentHost(targets[0])
	if inspection["status"] != "PARTIAL" || at(inspection, "facts", "nodeVersion") != "v22.7.4" || at(inspection, "facts", "dockerDaemon") != "unknown" || strings.Contains(encode(inspection), pw) {
		t.Fatal(inspection)
	}
	testMixedDockerSection(t, call, id)
	for unit, want := range map[string]string{"example.service": "RUNNING", "absent.service": "MISSING"} {
		op := uuid.NewString()
		if _, err := q.exec(`insert into runtime_operations(id,server_id,actor_id,type,instance_id,name,action,status,created_at)
			select ?,?,id,'SYSTEMD',?,?,'START','UNCERTAIN',0 from users where username='root'`, op, id, unit, unit); err != nil {
			t.Fatal(err)
		}
		result := data(call("POST", "servers/"+id+"/runtime-services/actions/"+op+"/check", nil, 201))
		if result["observed"] != want || result["status"] != "UNCERTAIN" {
			t.Fatal(result)
		}
	}
	checkLiveServiceImpact(t, q, id, &liveUnitDenied, call, data)
	checkManualInspections(t, q, id, &kernelRevision, call, data)
	snapshotPath := "monitoring/servers/" + id + "/snapshots"
	previous := data(call("GET", "monitoring/settings", nil, 200))["enabled"]
	call("PATCH", "monitoring/settings", object{"enabled": true}, 200)
	defer call("PATCH", "monitoring/settings", object{"enabled": previous}, 200)
	testHostSampling(t, q, id)
	testManualHostRefresh(t, q, id, call, data)
	snap := data(call("POST", snapshotPath, nil, 201))
	if snap["status"] != "PARTIAL" || !strings.Contains(encode(snap["data"]), "DOCKER_PARTIAL") {
		t.Fatal("snapshot lost host data when the Docker socket was unavailable", snap)
	}
	since := data(call("GET", snapshotPath+"/"+field(snap, "id"), nil, 200))
	if encode(since) != encode(snap) {
		t.Fatal("stored snapshot differs from capture", since, snap)
	}

	// Reserve without touching a remote host so each race can be replayed deterministically.
	for _, scenario := range []string{"expires", "disabled", "rebound"} {
		claim, e := q.reserveSnapshot(id)
		if e != nil {
			t.Fatal(e)
		}
		call("POST", snapshotPath, nil, 409)
		switch scenario {
		case "expires":
			claim.Started -= snapshotLeaseMs
			if _, e = q.exec("update incident_snapshots set started_at=? where id=?", claim.Started, claim.ID); e != nil {
				t.Fatal(e)
			}
		case "disabled":
			call("PATCH", "monitoring/servers/"+id, object{"enabled": false}, 200)
			call("PATCH", "monitoring/servers/"+id, object{"enabled": true}, 200)
			call("POST", snapshotPath, nil, 409)
		case "rebound":
			if _, e = q.exec("update servers set username='changed' where id=?", id); e != nil {
				t.Fatal(e)
			}
		}
		if _, e = q.finishSnapshot(claim, &hostsnapshot.Sample{Interval: 450}); e != nil {
			t.Fatal(e)
		}
		stored := data(call("GET", snapshotPath+"/"+claim.ID, nil, 200))
		if stored["status"] != "INTERRUPTED" || stored["data"] != nil {
			t.Fatal(scenario, stored)
		}
		if scenario == "rebound" {
			if _, e = q.exec("update servers set username='ops' where id=?", id); e != nil {
				t.Fatal(e)
			}
		}
	}
	file := data(call("POST", "config-files/previews", object{"serverIds": []string{id}, "sensitive": true, "path": "/tmp/config.ini", "validation": "NONE", "content": "fixture-value"}, 201))
	if at(file["targets"].([]any)[0], "state") != "MISSING" || strings.Contains(encode(file), "fixture-value") {
		t.Fatal("unsafe or failed SSH file preview", file)
	}
	confirmPath := "config-files/previews/" + field(file, "id") + "/confirm"
	call("POST", confirmPath, object{"serverIds": []string{id}, "createServerIds": []string{}}, 400)
	chosen := object{"serverIds": []string{id}, "createServerIds": []string{id}}
	task := data(call("POST", confirmPath, chosen, 201))
	if task["taskId"] == nil || data(call("POST", confirmPath, chosen, 201))["taskId"] != task["taskId"] {
		t.Fatal("duplicate file confirmation", task)
	}
	result := call("POST", "servers/"+id+"/test", nil, 201)
	if strings.Contains(result.Body.String(), pw) {
		t.Fatal("secret returned from probe")
	}
	s := data(result)["server"].(object)
	if s["status"] != "ONLINE" || s["osType"] != "Linux Fixture" {
		t.Fatal("missing server observation", s)
	}
	testCollectorReaders(t, q, id, &logReads)
	route := "credentials/" + cid + "/usage/check"
	input := object{"kind": "server", "target": id}
	if data(call("POST", route, input, 201))["status"] != "VERIFIED" {
		t.Fatal("SSH did not verify")
	}
	call("PATCH", "credentials/"+cid, object{"secret": object{"password": "wrong-password"}}, 200)
	if data(call("POST", route, input, 201))["status"] != "FAILED" {
		t.Fatal("rotated credential was used as prior identity")
	}
	for _, path := range []string{"credentials", "credentials/" + cid + "/usage", "audit", "servers/" + id} {
		body := call("GET", path, nil, 200).Body.String()
		if strings.Contains(body, pw) || strings.Contains(body, ciphertext) || strings.Contains(body, "wrong-password") {
			t.Fatalf("credential material visible at %s", path)
		}
	}
}
