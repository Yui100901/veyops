package transport

import (
	"context"
	"testing"
)

func TestLimitsSharedBetweenFileChecksAndJobs(t *testing.T) {
	l := &Limits{}
	var releases []func()
	for _, file := range []bool{true, true, false, false} {
		release, ok := l.TryAcquire("busy", file)
		if !ok {
			t.Fatal("early rejection")
		}
		releases = append(releases, release)
	}
	if _, ok := l.TryAcquire("busy", false); ok {
		t.Fatal("exceeded host limit")
	}
	other, ok := l.TryAcquire("free", true)
	if !ok {
		t.Fatal("unrelated host blocked")
	}
	other()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := l.Acquire(ctx, "busy", true); err == nil {
		t.Fatal("cancelled waiter admitted")
	}
	releases[2]()
	if _, ok = l.TryAcquire("busy", true); ok {
		t.Fatal("file limit bypassed")
	}
	releases[0]()
	releases[0]()
	release, e := l.Acquire(t.Context(), "busy", true)
	if e != nil {
		t.Fatal(e)
	}
	release()
	for _, f := range releases {
		f()
	}
}
