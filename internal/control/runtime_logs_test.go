package control

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func TestRuntimeLogCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := runtimeLogCache{}
		g := runtimeLogGroup{slots: make(chan struct{}, 1)}
		gate := make(chan struct{})
		reads := 0
		sample := func() (*runtimeLogSample, error) {
			return sharedLogRead(t.Context(), &g, "one", func(_ context.Context) (*runtimeLogSample, error) {
				return c.sample("one", func() ([]string, error) { reads++; <-gate; return []string{"text"}, nil })
			})
		}
		out := make(chan *runtimeLogSample, 8)
		for range cap(out) {
			go func() {
				s, err := sample()
				if err != nil {
					t.Error(err)
				}
				out <- s
			}()
		}
		synctest.Wait()
		if reads != 1 {
			t.Fatal("did not share slow read", reads)
		}
		_, err := sharedLogRead(t.Context(), &g, "two", func(context.Context) (string, error) { return "unexpected", nil })
		if p, ok := err.(*problem); !ok || p.status != 503 {
			t.Fatal("missing concurrency limit", err)
		}
		close(gate)
		first := <-out
		c.remember(first)
		c.remember(first)
		checkCache := func(count, bytes int) {
			t.Helper()
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(c.recent) != count || c.bytes != bytes {
				t.Fatalf("cache contains %d entries, %d bytes", len(c.recent), c.bytes)
			}
		}
		checkCache(1, 4)
		for range cap(out) - 1 {
			if got := <-out; got != first {
				t.Fatal("sample mismatch")
			}
		}
		time.Sleep(runtimeLogTTL + time.Millisecond)
		synctest.Wait()
		checkCache(0, 0)
		next, err := sample()
		if err != nil || next.cursor != first.cursor || next.at <= first.at || reads != 2 {
			t.Fatal(next, err, reads)
		}
	})
}

func TestRuntimeLogHTTP(t *testing.T) {
	controlDatabases(t, testRuntimeLogHTTP)
}

func setupRuntimeHTTP(t *testing.T, driver, location string, fixture *runtimeLogFixture) (*request, http.Handler, string, string) {
	return setupRuntimeTarget(t, driver, location, "ops", "private-host", func(q *request) (int, string) {
		fixture.revoke = func() {
			if _, err := q.exec("update auth_sessions set revoked_at=1"); err != nil {
				t.Error(err)
			}
		}
		return fixture.start(t)
	})
}

func setupRuntimeTarget(t *testing.T, driver, location string, username, password string, start func(*request) (int, string)) (*request, http.Handler, string, string) {
	t.Helper()
	db, err := store.Open(t.Context(), driver, location, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	api := New(db, false)
	api.Vault, _ = secrets.New(make([]byte, 32))
	q := api.recoveryRequest(t.Context())
	r := chi.NewRouter()
	api.Register(r, map[string]bool{"docker-inventory": true}, "test")
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	server, token := uuid.NewString(), randomHex(32)
	put("insert into users(id,username,password_hash,role,created_at,updated_at) values('user','reader','x','VIEWER',0,0)")
	put("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) values('session','user',?,?,0)", tokenHash(token), now()+60000)
	credential := func(id, kind, value string) {
		enc, err := api.Vault.Seal(map[string]string{"password": value})
		if err != nil {
			t.Fatal(err)
		}
		put("insert into credentials(id,name,type,ciphertext,nonce,auth_tag,created_by,created_at,updated_at) values(?,?,?,?,?,?,'user',0,0)", id, id, kind, enc.Ciphertext, enc.Nonce, enc.Tag)
	}
	credential("ssh", "SSH_PASSWORD", password)
	credential("project", "ENVIRONMENT_VARIABLE", "private-project")
	credential("extra", "ENVIRONMENT_VARIABLE", "test")
	put("insert into projects(id,name,slug,created_by,created_at,updated_at) values('p','shop','shop','user',0,0)")
	put("insert into services(id,project_id,name,slug,runtime_name,created_at,updated_at) values('s','p','orders','orders','orders',0,0)")
	put("insert into project_variables(id,project_id,key,credential_id,is_secret) values('v','p','TOKEN','project',1)")

	port, fp := start(q)
	put("insert into servers(id,name,host,port,username,credential_id,host_key_fingerprint,created_at,updated_at) values(?,'fixture','127.0.0.1',?,?,'ssh',?,0,0)", server, port, username, fp)
	return q, r, server, token
}

func testRuntimeLogHTTP(t *testing.T, driver, location string) {
	fixture := runtimeLogFixture{container: strings.Repeat("d", 64)}
	q, r, server, token := setupRuntimeHTTP(t, driver, location, &fixture)
	put := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	call := func(query string, status int) object {
		t.Helper()
		req := httptest.NewRequest("GET", prefix+"servers/"+server+"/runtime-services/logs?"+query, nil)
		req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if strings.Contains(res.Body.String(), "private-") || strings.Contains(res.Body.String(), "discard") {
			t.Fatal("disclosed raw content")
		}
		if res.Code != status {
			t.Fatalf("%s: got %d, want %d: %s", query, res.Code, status, res.Body.String())
		}
		var body struct{ Data object }
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Data
	}
	const journal = "type=SYSTEMD&id=orders.service"
	docker := "type=DOCKER&id=" + fixture.container
	for _, p := range []string{"type=DOCKER&id=short", journal + "&cursor=", journal + "&limit=201", journal + "&limit=0", journal + "&type=DOCKER", journal + "&unknown=x", "type=SYSTEMD&id=-bad.service", "type=SYSTEMD&id=bad@.service", "type=SYSTEMD&id=bad%3Brun.service"} {
		call(p, 400)
	}
	result := call(journal, 200)
	if got := encode(result["lines"]); got != `["[REDACTED] [REDACTED]","password=[REDACTED]"]` {
		t.Fatal(got)
	}
	cur := "&cursor=" + field(result, "cursor")
	again := call(journal+cur, 200)
	if again["unchanged"] != true || encode(again["lines"]) != "[]" || again["observedAt"] != result["observedAt"] || fixture.journals.Load() != 1 {
		t.Fatal(again)
	}
	put("update users set role='OPERATOR'")
	if changed := call(journal+cur, 200); changed["unchanged"] != false || fixture.journals.Load() != 2 {
		t.Fatal(changed)
	}
	if short := call(journal+"&limit=1", 200); encode(short["lines"]) != `["password=[REDACTED]"]` {
		t.Fatal(short)
	}
	if idle := call("type=SYSTEMD&id=inactive.service", 200); encode(idle["lines"]) != "[]" {
		t.Fatal(idle)
	}
	call("type=SYSTEMD&id=missing.service", 404)
	call("type=SYSTEMD&id=restart.service", 409)
	call("type=SYSTEMD&id=denied.service", 502)
	first := call(docker, 200)
	if got := encode(first["lines"]); got != `["[stdout] test [REDACTED] [REDACTED]","[stderr] api_key=[REDACTED]"]` {
		t.Fatal(got)
	}
	docker += "&cursor=" + field(first, "cursor")
	if same := call(docker, 200); same["unchanged"] != true || fixture.dockerReads.Load() != 1 {
		t.Fatal(same)
	}
	put("insert into project_variables(id,project_id,key,credential_id,is_secret) values('v2','p','MORE','extra',1)")
	if changed := call(docker, 200); changed["unchanged"] != false || strings.Contains(encode(changed["lines"]), "test") || fixture.dockerReads.Load() != 2 {
		t.Fatal(changed)
	}
	fixture.replace.Store(true)
	call(docker+"&limit=30", 409)
	if fixture.dockerReads.Load() != 2 {
		t.Fatal("read from a replaced engine")
	}
	call("type=SYSTEMD&id=revoked.service", 401)
	put("update auth_sessions set revoked_at=null")
	// The earlier caller's discarded output must not be served from a cache.
	call("type=SYSTEMD&id=revoked.service", 401)
}

type runtimeLogFixture struct {
	container             string
	journals, dockerReads atomic.Int32
	replace               atomic.Bool
	info                  atomic.Int32
	revoke                func()
	engineAction          func(http.ResponseWriter, *http.Request, string) bool
	exactCommand          bool // Fixtures executing the command must keep its original shell quoting.
	unitAction            func(ssh.Channel, string) bool
}

func (f *runtimeLogFixture) start(t *testing.T) (int, string) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("API-Version", "1.48")
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/v1.48")
		if f.engineAction != nil && f.engineAction(w, r, path) {
			return
		}
		switch path {
		case "/_ping":
			fmt.Fprint(w, "OK")
		case "/info":
			name := "first"
			if f.replace.Load() && f.info.Add(1) > 1 {
				name = "second"
			}
			fmt.Fprintf(w, `{"ID":%q}`, name)
		case "/containers/" + f.container + "/json":
			fmt.Fprintf(w, `{"Id":%q,"Name":"/api","Config":{"Tty":false,"Labels":{"io.veyops.service":"orders"}},"HostConfig":{"LogConfig":{"Type":"json-file"}}}`, f.container)
		case "/containers/" + f.container + "/logs":
			f.dockerReads.Add(1)
			if r.URL.Query().Get("tail") != "50" || r.URL.Query().Get("timestamps") != "1" {
				t.Error("wrong log options")
			}
			write := func(source byte, text string) {
				var header [8]byte
				header[0] = source
				binary.BigEndian.PutUint32(header[4:], uint32(len(text)))
				w.Write(header[:])
				io.WriteString(w, text)
			}
			write(1, "test private-")
			write(2, "api_key=private-key\n")
			write(1, "host private-project\n")
		default:
			t.Error("unexpected Engine request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	return f.forwardEngine(t, engine)
}

func (f *runtimeLogFixture) forwardEngine(t *testing.T, engine *httptest.Server) (int, string) {
	t.Cleanup(engine.Close)
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, key []byte) (*ssh.Permissions, error) {
		if string(key) != "private-host" {
			return nil, errors.New("wrong credential")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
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
				c, channels, requests, err := ssh.NewServerConn(conn, &config)
				if err != nil {
					return
				}
				defer c.Close()
				go ssh.DiscardRequests(requests)
				for ch := range channels {
					channel, requests, err := ch.Accept()
					if err != nil {
						return
					}
					if ch.ChannelType() == "direct-streamlocal@openssh.com" {
						go ssh.DiscardRequests(requests)
						target, err := net.Dial("tcp", engine.Listener.Addr().String())
						if err != nil {
							t.Error(err)
							return
						}
						wg.Go(func() { defer target.Close(); io.Copy(target, channel) })
						wg.Go(func() { defer channel.Close(); io.Copy(channel, target) })
					} else {
						for req := range requests {
							if req.Type == "exec" {
								wg.Go(func() { f.unit(t, channel, req) })
								break
							}
							req.Reply(false, nil)
						}
					}
				}
			})
		}
	})
	t.Cleanup(func() { listener.Close(); wg.Wait() })
	return listener.Addr().(*net.TCPAddr).Port, ssh.FingerprintSHA256(signer.PublicKey())
}

func (f *runtimeLogFixture) unit(t *testing.T, ch ssh.Channel, req *ssh.Request) {
	var p struct{ Command string }
	if ssh.Unmarshal(req.Payload, &p) != nil {
		req.Reply(false, nil)
		return
	}
	req.Reply(true, nil)
	defer ch.Close()
	code := uint32(0)
	cmd := strings.ReplaceAll(p.Command, "'\\''", "'")
	if f.exactCommand {
		cmd = p.Command
	}
	if strings.Contains(cmd, "VEYOPS_IMAGE_LOCKED") {
		fmt.Fprintln(ch, "VEYOPS_IMAGE_LOCKED")
		buf := make([]byte, len("release\n"))
		if _, err := io.ReadFull(ch, buf); err != nil || string(buf) != "release\n" {
			code = 1
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
		return
	}
	if f.unitAction != nil && f.unitAction(ch, cmd) {
		return
	}
	isLogs := strings.Contains(cmd, "journalctl --system")
	_, name, ok := strings.Cut(cmd, "Monotonic -- '")
	name, _, _ = strings.Cut(name, "'")
	if !ok {
		t.Error("missing unit check")
	}
	invocation := strings.Repeat("a", 32)
	if !isLogs {
		state := "active"
		if name == "inactive.service" {
			state = "inactive"
		}
		fmt.Fprintf(ch, "Id=%s\nLoadState=loaded\nActiveState=%s\nInvocationID=%s\n", name, state, invocation)
		if name == "missing.service" {
			io.WriteString(ch.Stderr(), "No such unit")
			code = 1
		}
	} else {
		f.journals.Add(1)
		if strings.Contains(cmd, "_SYSTEMD_INVOCATION_ID='"+invocation+"'") != (name != "inactive.service") || !strings.Contains(cmd, "VEYOPS_RUNTIME_UNIT_CHANGED") {
			t.Error("unbound journal read")
		}
		switch name {
		case "restart.service":
			io.WriteString(ch, "discard")
			io.WriteString(ch.Stderr(), "VEYOPS_RUNTIME_UNIT_CHANGED\n")
			code = 1
		case "denied.service":
			io.WriteString(ch, "discard")
			io.WriteString(ch.Stderr(), "Permission denied: private-error")
		case "inactive.service":
			io.WriteString(ch, "-- No entries --\n")
		case "revoked.service":
			f.revoke()
			io.WriteString(ch, "discard")
		default:
			io.WriteString(ch, "private-host private-project\r\npassword=private-value\n")
		}
	}
	ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
}

func TestRuntimeLogRedaction(t *testing.T) {
	for _, space := range []string{"\u3000", "\u00a0", "\uFEFF", "\v", "\t"} {
		for _, text := range []string{
			"password" + space + "=" + space + "fixture-secret",
			"Authorization:" + space + "Bearer" + space + "fixture-secret",
			"\"refresh_token\"" + space + ":" + space + "\"fixture-secret\"",
		} {
			if got := redactLogText(text, nil); strings.Contains(got, "fixture-secret") || !strings.Contains(got, "[REDACTED]") {
				t.Fatalf("unsafe output for %q", text)
			}
		}
	}
	if line := boundedRuntimeLine(strings.Repeat("🌙", 4096) + "x"); line != strings.Repeat("🌙", 4096)+"…" {
		t.Fatal("invalid UTF-16 line limit")
	}
}
