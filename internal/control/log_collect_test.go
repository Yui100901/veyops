package control

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func serveJournalFixture(req *ssh.Request, session ssh.Channel, reads *atomic.Int32) bool {
	var p struct{ Command string }
	if req.Type != "exec" || ssh.Unmarshal(req.Payload, &p) != nil {
		return false
	}
	switch {
	case strings.Contains(p.Command, "systemctl show"):
		req.Reply(true, nil)
		io.WriteString(session, "loaded\n")
	case strings.Contains(p.Command, "journalctl --system"):
		req.Reply(true, nil)
		n := reads.Add(1)
		json.NewEncoder(session).Encode(object{"__CURSOR": fmt.Sprintf("entry-%d", n), "__REALTIME_TIMESTAMP": fmt.Sprint(time.Now().UnixMicro()), "MESSAGE": "fixture probe-password-fixture password=journal-test-secret"})
	default:
		return false
	}
	session.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	session.Close()
	return true
}

// Pause a subscriber at its first write, after it has joined the shared window.
type stalledLogResponse struct {
	*httptest.ResponseRecorder
	started  chan struct{}
	release  chan struct{}
	deadline time.Time
}

func (w *stalledLogResponse) SetWriteDeadline(d time.Time) error { w.deadline = d; return nil }
func (w *stalledLogResponse) Write(p []byte) (int, error) {
	close(w.started)
	<-w.release
	return 0, io.ErrClosedPipe
}

func testCollectorReaders(t *testing.T, q *request, host string, reads *atomic.Int32) {
	t.Helper()
	monitor, source, token := uuid.NewString(), uuid.NewString(), tokenHash(uuid.NewString())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := q.exec(sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("insert into service_monitors(id,name,revision,runtime_name) values(?,'journal-test',1,'fixture')", monitor)
	exec("insert into service_log_sources(id,monitor_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,'SYSTEMD',?,1,1,0,0,0,0)", source, monitor, host, `{"kind":"SYSTEMD_UNIT","unit":"fixture.service"}`)
	exec("insert into auth_sessions(id,user_id,token_hash,expires_at,created_at) select ?,id,?,?,? from users where username='root'", uuid.NewString(), tokenHash(token), now()+300000, now())
	r := chi.NewRouter()
	q.api.logViews(r)
	server := httptest.NewServer(r)
	defer server.Close()
	// Bound the test if a revoked subscriber does not terminate at the next heartbeat.
	client := &http.Client{Timeout: 45 * time.Second}
	defer client.CloseIdleConnections()
	for idx, n := range []int{1, 10, 50} {
		func() {
			var bodies []io.ReadCloser
			defer func() {
				for _, b := range bodies {
					b.Close()
				}
			}()
			active := n
			if n == 50 {
				active--
				w := &stalledLogResponse{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), release: make(chan struct{})}
				ctx, cancel := context.WithCancel(t.Context())
				req := httptest.NewRequestWithContext(ctx, "GET", prefix+"service-monitors/"+monitor+"/logs/stream", nil)
				req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
				done := make(chan struct{})
				go func() { defer close(done); r.ServeHTTP(w, req) }()
				defer func() { cancel(); close(w.release); <-done }()
				select {
				case <-w.started:
				case <-time.After(5 * time.Second):
					t.Fatal("reader did not enter first write")
				}
				if left := time.Until(w.deadline); left <= 0 || left > 5*time.Second {
					t.Fatal("SSE write missing bounded deadline", left)
				}
			}
			for range active {
				req, e := http.NewRequestWithContext(t.Context(), "GET", server.URL+prefix+"service-monitors/"+monitor+"/logs/stream", nil)
				if e != nil {
					t.Fatal(e)
				}
				req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
				resp, e := client.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				bodies = append(bodies, resp.Body)
				if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
					t.Fatalf("SSE status %v", resp.Status)
				}
			}
			// Leave readers unconsumed while two workers compete to read the same source.
			exec("update service_log_sources set next_at=0 where id=?", source)
			at := now()
			errs := make(chan error, 2)
			for range 2 {
				go func() { errs <- q.api.CollectDueServiceLogs(t.Context(), at) }()
			}
			for range 2 {
				if e := <-errs; e != nil {
					t.Fatal(e)
				}
			}
			var count int
			var msg, cursor string
			if e := q.row("select count(*),coalesce(max(message),'') from service_log_entries where source_id=?", source).Scan(&count, &msg); e != nil {
				t.Fatal(e)
			}
			if e := q.row("select cursor from service_log_streams where source_id=?", source).Scan(&cursor); e != nil {
				rows, _ := q.rows("select error from service_log_sources where id=?", source)
				t.Fatal(e, rows)
			}
			if reads.Load() != int32(idx+1) || count != idx+1 || msg != "fixture [REDACTED] password=[REDACTED]" || !strings.Contains(cursor, fmt.Sprintf("entry-%d", idx+1)) {
				t.Fatalf("%d readers: %d reads %d entries, message %q cursor %q", n, reads.Load(), count, msg, cursor)
			}
			if n == 50 {
				// A manual refresh must read the selected source even while its next background run is in the future.
				req := httptest.NewRequest("POST", prefix+"service-monitors/"+monitor+"/logs/refresh", strings.NewReader(encode(object{"sourceIds": []string{source}})))
				req.AddCookie(&http.Cookie{Name: "veyops_session", Value: token})
				response := httptest.NewRecorder()
				r.ServeHTTP(response, req)
				var output struct{ Data struct{ Items []object } }
				if response.Code != 201 || json.Unmarshal(response.Body.Bytes(), &output) != nil || len(output.Data.Items) != 1 || output.Data.Items[0]["status"] != "OK" || reads.Load() != 4 {
					t.Fatal(response.Code, response.Body.String(), reads.Load())
				}
				for _, b := range bodies[1:] {
					b.Close()
				}
				exec("update auth_sessions set revoked_at=? where token_hash=?", now(), tokenHash(token))
				body, e := io.ReadAll(bodies[0])
				if e != nil || !bytes.Contains(body, []byte("data: ")) {
					t.Fatal("revoked SSE stream did not end cleanly", e)
				}
			}
		}()
	}
	exec("update service_log_sources set next_at=0 where id=?", source)
	claims, e := q.claimLogSources(now())
	if e != nil || len(claims) != 1 || claims[0].ID != source {
		t.Fatal("missing source claim", claims, e)
	}
	exec("update service_log_sources set lease=?,lease_until=? where id=?", uuid.NewString(), now()+60000, source)
	ok, e := q.storeLogPage(claims[0], "fixture.service", "fixture.service", sourcePage{Cursor: logPosition{Journal: "stale"}}, nil)
	if e != nil || ok {
		t.Fatal("late result accepted", ok, e)
	}
	var cursor string
	if e = q.row("select cursor from service_log_streams where source_id=?", source).Scan(&cursor); e != nil || !strings.Contains(cursor, "entry-4") {
		t.Fatal(cursor, e)
	}
	exec("delete from service_log_sources where id=?", source)
}

func TestDockerLogCursorFrames(t *testing.T) {
	stamp := "2026-01-02T03:04:05.123456789Z"
	var data bytes.Buffer
	frame := func(stream byte, b string) {
		var h [8]byte
		h[0] = stream
		binary.BigEndian.PutUint32(h[4:], uint32(len(b)))
		data.Write(h[:])
		data.WriteString(b)
	}
	frame(1, stamp+" first")
	frame(2, stamp+" second\n")
	frame(1, "-suffix\n")
	for i := range 2 {
		page, e := dockerPage(bytes.NewReader(data.Bytes()), false, logPosition{Stamp: stamp, Count: i}, 0)
		if e != nil || len(page.Lines) != 2-i || page.Lines[1-i].Stream != "stderr" || page.Cursor.Count != 2 || page.Lines[1-i].Identity != stamp+"#2" {
			t.Fatal(page, e)
		}
		if i == 0 && page.Lines[0].Text != "first-suffix" {
			t.Fatal(page.Lines[0])
		}
	}
	if _, e := dockerPage(bytes.NewReader(data.Bytes()[:data.Len()-2]), false, logPosition{}, 0); e == nil {
		t.Fatal("truncated Docker frame accepted")
	}
	page, e := dockerPage(strings.NewReader(stamp+" tty\n"), true, logPosition{}, 0)
	if e != nil || len(page.Lines) != 1 || page.Lines[0].Stream != "combined" {
		t.Fatal(page, e)
	}
}
