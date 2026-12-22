package bootstrap

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/modules"
)

func TestModuleTimerOwnership(t *testing.T) {
	install, e := modules.NewInstallation("full")
	if e != nil {
		t.Fatal(e)
	}
	install.Enable = []string{"monitor"}
	p, e := install.Resolve()
	if e != nil {
		t.Fatal(e)
	}
	scans := newScanSet(p)
	var loops []func(context.Context)
	var calls atomic.Int64
	called := make(chan struct{}, 16)
	scans.add("GraphTick", &loops, time.Hour, func(context.Context, int64) error { calls.Add(1); called <- struct{}{}; return nil })
	if len(loops) != 1 || p.Has("flows") {
		t.Fatal("should be registered and dormant")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan struct{})
	go func() { defer close(done); loops[0](ctx) }()
	var rev int64
	toggle := func(name, action string) {
		t.Helper()
		done := p.Exclusive()
		defer done()
		_, next, e := p.Change(name, action)
		if e != nil {
			t.Fatal(e)
		}
		rev++
		if e = p.Publish(rev, next, nil); e != nil {
			t.Fatal(e)
		}
	}
	toggle("flows", "ENABLE")
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("timer did not resume")
	}
	toggle("mqtt", "ENABLE")
	toggle("mqtt", "DISABLE")
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatal("unrelated change re-fired a timer")
	}
	for i := int64(2); i < 6; i++ {
		toggle("flows", "DISABLE")
		time.Sleep(20 * time.Millisecond)
		if calls.Load() != i-1 || slices.Contains(p.Bindings("timer"), "GraphTick") {
			t.Fatal("disabled timer active")
		}
		toggle("flows", "ENABLE")
		select {
		case <-called:
		case <-time.After(3 * time.Second):
			t.Fatal("missed enable")
		}
	}
	stop()
	<-done
	if calls.Load() != 5 {
		t.Fatal(calls.Load())
	}
}
