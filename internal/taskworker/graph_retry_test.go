package taskworker

import (
	"testing"
	"time"
)

func TestGraphRetryPolicy(t *testing.T) {
	code := 75
	p := &GraphRetry{Safe: true, Count: 3, Backoff: 1, ExitCodes: []int{75}}
	g := &GraphCommand{Retry: p}
	step := Step{Key: "build"}
	confirmed := Result{Status: "FAILED", Phase: "DISPATCHED", Exit: &code}
	for i, seconds := range []int{1, 2, 4, 0} {
		if delay := g.retryDelay(step, confirmed, i); delay != time.Duration(seconds)*time.Second {
			t.Fatal(i, delay)
		}
	}
	for _, key := range []string{"install", "capture", "docker-build", "materialize", "release", "cleanup"} {
		if g.retryDelay(Step{Key: key}, confirmed, 0) != 0 {
			t.Fatal(key)
		}
	}
	for _, failed := range []Result{uncertain(""), {Status: "NEEDS_ATTENTION", Exit: &code, Phase: "DISPATCHED"}, {Status: "TIMED_OUT", Exit: &code, Phase: "DISPATCHED"}, {Status: "FAILED", Exit: &code, Phase: "AUTHENTICATION"}, {Status: "FAILED", Phase: "DISPATCHED"}, {Status: "CANCELLED", Phase: "DISPATCHED", Exit: &code}, success()} {
		if g.retryDelay(step, failed, 0) != 0 {
			t.Fatal(failed)
		}
	}
	for _, codes := range [][]int{{0}, {75, 75}, {-1}, {125}, {255}, nil} {
		p.ExitCodes = codes
		if p.Valid() {
			t.Fatal(codes)
		}
	}
	p.ExitCodes = []int{75}
	p.Safe = false
	if g.retryDelay(step, confirmed, 0) != 0 {
		t.Fatal("missing declaration")
	}
}
