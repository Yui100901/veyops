package control

import (
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checkRotation(t *testing.T, q *request, project string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	var pause atomic.Bool
	entered, release := make(chan struct{}, 1), make(chan struct{})
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pw, _ := r.BasicAuth()
		if pw != "fixture-secret" {
			w.WriteHeader(403)
			return
		}
		if pause.Load() {
			entered <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		pkt := func(s string) { fmt.Fprintf(w, "%04x%s", len(s)+4, s) }
		pkt("# service=git-upload-pack\n")
		fmt.Fprint(w, "0000")
		pkt(strings.Repeat("1", 40) + " HEAD\x00symref=HEAD:refs/heads/main\n")
		pkt(strings.Repeat("1", 40) + " refs/heads/main\n")
		fmt.Fprint(w, "0000")
	}))
	defer remote.Close()
	cred := data(call("POST", "credentials", object{"name": "check", "type": "GIT_TOKEN", "secret": object{"token": "fixture-secret"}}, 201))
	cid := field(cred, "id")
	rid := uuid.NewString()
	if _, err := q.exec("insert into repositories(id,project_id,name,clone_url,default_branch,credential_id,created_at,updated_at) values(?,?,'http',?,'',?,0,0)", rid, project, remote.URL, cid); err != nil {
		t.Fatal(err)
	}
	route := "credentials/" + cid + "/usage/check"
	input := object{"kind": "repo", "target": rid}
	if got := data(call("POST", route, input, 201))["status"]; got != "ACCESSIBLE" {
		t.Fatal(got)
	}
	for _, rotation := range []bool{false, true} {
		release = make(chan struct{})
		pause.Store(true)
		done := make(chan struct{})
		go func() { defer close(done); call("POST", route, input, 409) }()
		select {
		case <-entered:
		case <-time.After(4 * time.Second):
			close(release)
			t.Fatal("remote check did not start")
		}
		if rotation {
			call("PATCH", "credentials/"+cid, object{"secret": object{"token": "new-password"}}, 200)
		} else {
			call("PATCH", "credentials/"+cid, object{"status": "DISABLED"}, 200)
			call("PATCH", "credentials/"+cid, object{"status": "ACTIVE"}, 200)
		}
		pause.Store(false)
		close(release)
		<-done
		if !rotation && data(call("POST", route, input, 201))["status"] != "ACCESSIBLE" {
			t.Fatal("reactivation did not preserve the encrypted credential")
		}
	}
	if got := data(call("POST", route, input, 201))["status"]; got != "FAILED" {
		t.Fatal(got)
	}
}
