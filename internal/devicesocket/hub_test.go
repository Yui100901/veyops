package devicesocket

import (
	"context"
	"testing"
	"time"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/coder/websocket"
)

type fakeConn struct {
	calls int
	block chan struct{}
}

func (c *fakeConn) Write(ctx context.Context, _ websocket.MessageType, _ []byte) error {
	c.calls++
	if c.calls > 1 && c.block != nil {
		close(c.block)
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}
func (*fakeConn) CloseNow() error { return nil }

func TestSlowConsumerIsolation(t *testing.T) {
	h := &Hub{}
	open := func(id string, block chan struct{}) device.Command {
		i := Identity{Node: id, Endpoint: id, External: id, Revision: 1, Generation: "1", Grants: map[Scope]bool{{Key: "light.dim", Version: 1, Purpose: "DISPATCH", Revision: 1}: true}}
		s, e := h.Install(t.Context(), &fakeConn{block: block}, i, nil)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(s.Release)
		return device.Command{Endpoint: id, External: id, Revision: 1, Capability: "light.dim", Version: 1, RouteRevision: 1, Deadline: time.Now().Add(4 * time.Second).UnixMilli()}
	}
	blocked := make(chan struct{})
	first := open("a", blocked)
	second := open("b", nil)
	result := make(chan error, 1)
	go func() { _, e := h.Send(t.Context(), first); result <- e }()
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("expected a blocked write")
	}
	start := time.Now()
	if _, e := h.Send(t.Context(), second); e != nil || time.Since(start) > time.Second {
		t.Fatal(e)
	}
	select {
	case e := <-result:
		if e != context.DeadlineExceeded {
			t.Fatal("lost write should be ambiguous", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("consumer blocked the adapter")
	}
}
