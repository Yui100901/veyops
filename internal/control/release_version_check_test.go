package control

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/release"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Use a loopback SSH transport and a shared memory filesystem. The client
// used to set up the deployment is independent from the API's SFTP session.
func releaseSFTP(t *testing.T, reply *atomic.Value) (*sftp.Client, int, string) {
	t.Helper()
	files := sftp.InMemHandler()
	a, b := net.Pipe()
	admin := sftp.NewRequestServer(a, files)
	go admin.Serve()
	fs, err := sftp.NewClientPipe(b, b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fs.Close(); admin.Close() })
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) != "loopback-access" {
			return nil, errors.New("bad test credential")
		}
		return nil, nil
	}}
	config.AddHostKey(key)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer conn.Close()
				client, channels, requests, err := ssh.NewServerConn(conn, &config)
				if err != nil {
					return
				}
				defer client.Close()
				go ssh.DiscardRequests(requests)
				for ch := range channels {
					session, requests, err := ch.Accept()
					if err != nil {
						return
					}
					for req := range requests {
						if req.Type == "exec" {
							var e struct{ Command string }
							if ssh.Unmarshal(req.Payload, &e) != nil || !strings.Contains(e.Command, ".veyops-managed") || strings.Contains(e.Command, "rm --") {
								req.Reply(false, nil)
								break
							}
							req.Reply(true, nil)
							_, _ = session.Write([]byte(reply.Load().(string)))
							_, _ = session.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
							session.Close()
							break
						}
						var s struct{ Subsystem string }
						if req.Type != "subsystem" || ssh.Unmarshal(req.Payload, &s) != nil || s.Subsystem != "sftp" {
							req.Reply(false, nil)
							continue
						}
						req.Reply(true, nil)
						server := sftp.NewRequestServer(session, files)
						_ = server.Serve()
						_ = server.Close()
						break
					}
				}
			})
		}
	})
	t.Cleanup(func() { listener.Close(); wg.Wait() })
	return fs, listener.Addr().(*net.TCPAddr).Port, ssh.FingerprintSHA256(key.PublicKey())
}

func TestVersionCheckOverSFTP(t *testing.T) { controlDatabases(t, testVersionCheckOverSFTP) }

func testVersionCheckOverSFTP(t *testing.T, driver, location string) {
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	api.Vault, _ = secrets.New(make([]byte, 32))
	q := api.recoveryRequest(t.Context())
	router := chi.NewRouter()
	api.Register(router, map[string]bool{"deployment-config": true}, "fixture")
	put := func(s string, args ...any) {
		t.Helper()
		if _, err := q.exec(s, args...); err != nil {
			t.Fatal(err)
		}
	}
	project, service, env, host, other := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	token := randomHex(32)
	var reply atomic.Value
	reply.Store("")
	fs, port, fp := releaseSFTP(t, &reply)
	credential, err := api.Vault.Seal(map[string]string{"password": "loopback-access"})
	if err != nil {
		t.Fatal(err)
	}
	put("insert into users(id,username,role,password_hash,created_at,updated_at) values('u','runner','OPERATOR','x',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('token','u',?,?,0)", tokenHash(token), now()+600000)
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values(?,'project','project','u',0,0)", project)
	put("insert into services(id,project_id,name,slug,created_at,updated_at) values(?,?,'site','site',0,0)", service, project)
	put("insert into environments(id,project_id,name,slug,created_at,updated_at,default_target_selection_json) values(?,?,'demo','demo',0,0,?)", env, project, encode(object{"serverIds": []string{host, other}}))
	put("insert into credentials(id,name,type,nonce,ciphertext,auth_tag,created_by,created_at,updated_at) values('ssh','target','SSH_PASSWORD',?,?,?,'u',0,0)", credential.Nonce, credential.Ciphertext, credential.Tag)
	for i, id := range []string{host, other} {
		put("insert into servers(id,name,host,username,port,credential_id,host_key_fingerprint,created_at,updated_at) values(?,?,'127.0.0.1','account',?,'ssh',?,0,0)", id, []string{"a", "b"}[i], port, fp)
	}
	first, second := uuid.NewString(), uuid.NewString()
	const root = "/srv/site"
	for _, id := range []string{first, second} {
		if err = fs.MkdirAll(root + "/releases/" + id); err != nil {
			t.Fatal(err)
		}
	}
	marker, err := fs.Create(root + "/.veyops-managed")
	if err != nil {
		t.Fatal(err)
	}
	owner := strings.Join([]string{project, service, env}, ":")
	if _, err = marker.Write([]byte(owner)); err != nil {
		t.Fatal(err)
	}
	if err = marker.Close(); err != nil {
		t.Fatal(err)
	}
	empty := ""
	if err = release.Activate(fs, root, owner, first, &empty); err != nil {
		t.Fatal(err)
	}
	snapshot := object{"projectId": project, "serviceId": service, "environmentId": env, "releaseKey": first, "definition": object{"deployPath": root, "artifactType": "FILE"}}
	put("insert into pipelines(id,project_id,service_id,name,created_at,updated_at) values('p',?,?,'publish',0,0)", project, service)
	put("insert into pipeline_versions(id,pipeline_id,version,definition_json,created_by,created_at) values('v','p',1,'{}','u',0)")
	put("insert into tasks(id,name,task_type,status,payload_json,created_by,created_at,updated_at) values('task','site','PIPELINE','SUCCESS','{}','u',0,0)")
	put("insert into pipeline_runs(id,task_id,pipeline_id,pipeline_version_id,project_id,service_id,environment_id,git_ref,commit_sha,build_location_snapshot,artifact_type_snapshot,created_at) values('run','task','p','v',?,?,?,'main','abc123','TARGET','FILE',0)", project, service, env)
	put("insert into task_targets(id,task_id,server_id,server_name_snapshot,host_snapshot,status) values('target','task',?,'local','127.0.0.1','SUCCESS')", host)
	scopeKey := jsJSON([]string{project, service, host, "FILE", root})
	put("insert into deployment_records(id,pipeline_run_id,task_target_id,service_id,environment_id,server_id,status,started_at,activated_at,release_scope_key,deploy_path,release_snapshot_json) values('record','run','target',?,?,?,'SUCCESS',1,1,?,?,?)", service, env, host, scopeKey, root, encode(snapshot))
	base := prefix + "projects/" + project + "/services/" + service + "/version-checks"
	invoke := func(handler http.Handler, path string, body object, status int) object {
		t.Helper()
		method := "POST"
		if body == nil {
			method = "GET"
		}
		req := httptest.NewRequestWithContext(t.Context(), method, base+path, bytes.NewBufferString(encode(body)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("HTTP %d want %d: %s", w.Code, status, w.Body.String())
		}
		if strings.Contains(w.Body.String(), credential.Nonce) || strings.Contains(w.Body.String(), "loopback-access") {
			t.Fatal("credential in check report")
		}
		var out struct{ Data object }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Data
	}
	all := object{"environmentId": env}
	one := object{"environmentId": env, "serverIds": []string{host}}
	invoke(router, "", object{"environmentId": env, "serverIds": []string{host, host}}, 400)
	invoke(router, "", object{"environmentId": env, "serverIds": []string{uuid.NewString()}}, 400)
	invoke(router, "", object{"environmentId": uuid.NewString()}, 404)
	put("update users set role='VIEWER'")
	invoke(router, "", one, 403)
	put("update users set role='OPERATOR'")
	report := invoke(router, "", all, 201)
	if at(report, "counts", "MATCH") != float64(1) || at(report, "counts", "NO_EXPECTED") != float64(1) {
		t.Fatal(report)
	}
	if stored := invoke(router, "/"+field(report, "id"), nil, 200); encode(stored) != encode(report) {
		t.Fatalf("stored report differs: %v", stored)
	}
	if err = release.Activate(fs, root, owner, second, &first); err != nil {
		t.Fatal(err)
	}
	drift := invoke(router, "", one, 201)
	if at(drift, "counts", "DRIFT") != float64(1) || len(items(drift["targets"])) != 1 {
		t.Fatal(drift)
	}
	unknown := func(r object) {
		t.Helper()
		loc := obj(items(at(items(r["targets"])[0], "locations"))[0])
		if loc["status"] != "UNKNOWN" || loc["actual"] != nil || at(loc, "previous", "actual") != "releases/"+second {
			t.Fatal(r)
		}
	}
	// Mutate the binding in the window between the remote receipt and commit.
	for _, change := range []string{"update servers set username='changed'", "update deployment_records set release_version='superseded'"} {
		other := chi.NewRouter()
		checks := newReleaseChecks()
		checks.observe = func(ctx context.Context, q *request, target sshTarget, proof deliveryexec.VersionProof) deliveryexec.Reading {
			read := readLiveVersion(ctx, q, target, proof)
			if read.Status != "DRIFT" {
				t.Error(read)
			}
			if _, err := q.exec(change); err != nil {
				t.Error(err)
			}
			return read
		}
		api.direct(other, "POST", "projects/{project}/services/{service}/version-checks", 201, operator, checks.create)
		unknown(invoke(other, "", one, 201))
		put("update servers set username='account'")
	}
	// Reuse the same deployment as an ambiguous execution graph receipt.
	flowRun := uuid.NewString()
	graph := chi.NewRouter()
	api.Register(graph, map[string]bool{"execution-graphs": true}, "fixture")
	put("insert into execution_graphs(id,project_id,revision,draft_json,created_at,updated_at) values('graph',?,1,'{}',0,0)", project)
	put("insert into execution_graph_versions(id,graph_id,version,source_revision,definition_json,created_by,created_at) values('published','graph',1,1,'{}','u',0)")
	put(`insert into execution_flow_runs(id,project_id,graph_id,version,flow_id,flow_name,created_by,idempotency_key,request_hash,configuration_hash,inputs_json,status,created_at)
	 values(?,?,'graph',1,'start','release','u','one','hash','hash','{"simplified":{}}','NEEDS_ATTENTION',1)`, flowRun, project)
	put("insert into execution_node_runs(id,run_id,node_id,name,node_type,position,status,task_id,log) values('release',?,'ship','Ship','DEPLOY_ARTIFACT',1,'NEEDS_ATTENTION','task','')", flowRun)
	put("update task_targets set status='NEEDS_ATTENTION' where id='target'")
	snapshot["graphDeployment"] = object{"method": "FILE"}

	put("update deployment_records set release_scope_key=?,release_snapshot_json=?,release_path_key=?", scopeKey, encode(snapshot), root)
	pins, err := q.sshTargets([]string{host})
	if err != nil {
		t.Fatal(err)
	}
	put("update tasks set status='NEEDS_ATTENTION',payload_json=?", encode(object{"targets": pins}))
	base = prefix + "projects/" + project + "/execution-graph/runs/" + flowRun + "/nodes/ship/targets/" + host + "/inspect-release"
	reply.Store(first + "\nCLEAR\n" + root + "\n")
	inspection := invoke(graph, "", object{}, 201)
	if inspection["status"] != "CURRENT" || inspection["canReplan"] != true || inspection["activeReleaseId"] != "record" {
		t.Fatal(inspection)
	}
	reply.Store(first + "\nHELD\n" + root + "\n")
	locked := invoke(graph, "", object{}, 201)
	if locked["status"] != "CURRENT" || locked["canReplan"] != false || locked["locksPresent"] != true {
		t.Fatal(locked)
	}
	targets, err := q.graphRunTargets(flowRun)
	if err != nil || at(targets["task"][0], "inspection", "locksPresent") != true {
		t.Fatal(targets, err)
	}
	reply.Store(second + "\nCLEAR\n" + root + "\n")
	if unrecognized := invoke(graph, "", object{}, 201); unrecognized["status"] != "UNKNOWN" || unrecognized["canReplan"] != false {
		t.Fatal(unrecognized)
	}
	put("update tasks set status='RUNNING' where id='task'")
	invoke(graph, "", object{}, 409)
	put("update users set role='VIEWER'")
	invoke(graph, "", object{}, 403)
	put("update users set role='OPERATOR'")
	base = prefix + "projects/" + project + "/services/" + service + "/version-checks"
	if err = fs.Remove(root + "/.veyops-managed"); err != nil {
		t.Fatal(err)
	}
	unknown(invoke(router, "", one, 201))
}
