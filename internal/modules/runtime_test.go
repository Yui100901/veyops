package modules

import (
	"slices"
	"sync"
	"testing"
)

func TestRuntimeModuleClosure(t *testing.T) {
	p, _ := Resolve("")
	for _, v := range []string{"core", "access", "imaginary"} {
		if _, _, e := p.Change(v, "DISABLE"); e == nil {
			t.Fatal(v)
		}
	}
	affected, next, e := p.Change("flows", "DISABLE")
	if e != nil || !slices.Equal(affected, []string{"delivery", "flows"}) {
		t.Fatal(affected, e)
	}
	if !p.Has("flows") {
		t.Fatal("preview changed selection")
	}
	changed := p.Changed()
	if e = p.Publish(1, next, affected); e != nil {
		t.Fatal(e)
	}
	select {
	case <-changed:
	default:
		t.Fatal("missed generation change")
	}
	if !p.Draining("flows") || p.Has("flows") || !p.Has("monitor") || p.Allows("timer", "GraphTick") || !p.Allows("timer", "SampleServices") {
		t.Fatal(p.Names())
	}
	if _, _, e = p.Change("delivery", "ENABLE"); e == nil {
		t.Fatal("changed during drain")
	}
	if e = p.Publish(1, next, nil); e != nil {
		t.Fatal(e)
	}
	affected, next, e = p.Change("delivery", "ENABLE")
	if e != nil || !slices.Equal(affected, []string{"delivery", "flows"}) || !slices.Equal(next, p.Initial()) {
		t.Fatal(affected, next, e)
	}
	if !p.Potential().Has("flows") {
		t.Fatal("lost installed provider")
	}
}
func TestRuntimeModuleReaders(t *testing.T) {
	p, _ := Resolve("")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				deferDone := p.Admit()
				if p.Has("actions") != p.Allows("task", "NODE_ACTION") || p.Has("actions") && p.Draining("actions") {
					t.Error("torn snapshot")
				}
				deferDone()
				_ = p.Names()
				_ = p.Changed()
			}
		})
	}
	for i := int64(1); i <= 20; i++ {
		unlock := p.Exclusive()
		op := "DISABLE"
		if !p.Has("actions") {
			op = "ENABLE"
		}
		_, names, e := p.Change("actions", op)
		if e != nil || p.Publish(i, names, nil) != nil {
			t.Fatal(i, e)
		}
		unlock()
	}
	wg.Wait()
}
