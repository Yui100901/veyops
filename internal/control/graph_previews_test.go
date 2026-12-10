package control

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPreviewTimeoutRetainsOtherTargets(t *testing.T) {
	var count, peak atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := count.Add(1)
		defer count.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		if strings.HasSuffix(r.URL.Path, "/slow") {
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
			return
		}
		time.Sleep(3 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(object{"data": object{"configurationHash": strings.Repeat("a", 64)}})
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	q := &request{Request: httptest.NewRequest("POST", "/", nil), api: &API{SharedGraph: &SharedPlanGraph{Origin: u}}}
	ids := []string{"first", "second", "slow", "third", "fourth", "fifth", "sixth"}
	job := previewJob{q: q, path: "flows/start/_preview-targets/batch", ids: ids, targetTimeout: 100 * time.Millisecond}
	var events []object
	_, err := job.run(func(event object) { events = append(events, event) })
	p, ok := err.(*problem)
	if !ok || p.status != 504 {
		t.Fatalf("expected timeout, got %v", err)
	}
	failures := p.details["targetFailures"].([]object)
	if len(failures) != 1 || failures[0]["serverId"] != "slow" {
		t.Fatal(failures)
	}
	passed := p.details["targets"].([]object)
	if len(passed) != 6 || passed[0]["serverId"] != "first" || passed[5]["serverId"] != "sixth" {
		t.Fatal(passed)
	}
	if peak.Load() > 4 || len(events) != len(ids)+1 || events[len(events)-1]["completed"] != len(ids) {
		t.Fatal(peak.Load(), len(events))
	}
}
