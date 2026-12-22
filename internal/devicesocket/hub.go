// Package devicesocket owns authenticated, process-local native client
// connections. It does not authorize bindings or update tasks.
package devicesocket

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/coder/websocket"
)

const MaxMessage = 32 << 10

type Scope struct {
	Key      string
	Version  int
	Purpose  string
	Revision int64
}

type Identity struct {
	Node, Endpoint, External, Generation, CredentialVersion string
	Revision                                                int64
	Grants                                                  map[Scope]bool
}

type Health struct {
	State         string `json:"state"`
	Since         int64  `json:"since"`
	Attempts      int64  `json:"attempts"`
	Received      int64  `json:"received"`
	Rejected      int64  `json:"rejected"`
	LastHeartbeat int64  `json:"lastHeartbeat,omitempty"`
}
type counters struct {
	at, received, rejected, attempts, heartbeat atomic.Int64
	owner                                       atomic.Pointer[Session]
}

type slot struct {
	sync.RWMutex
	active *Session
}

type Hub struct {
	nodes     sync.Map // node -> *slot
	endpoints sync.Map // endpoint -> *counters
}

type connection interface {
	Write(context.Context, websocket.MessageType, []byte) error
	CloseNow() error
}

type Session struct {
	Identity
	conn    connection
	slot    *slot
	counter *counters
}

func (h *Hub) State(id string) Health {
	v, ok := h.endpoints.Load(id)
	if !ok {
		return Health{State: "OFFLINE"}
	}
	c := v.(*counters)
	health := Health{State: "OFFLINE", Since: c.at.Load(), Attempts: c.attempts.Load(), Received: c.received.Load(), Rejected: c.rejected.Load(), LastHeartbeat: c.heartbeat.Load()}
	if c.owner.Load() != nil {
		health.State = "ONLINE"
	}
	return health
}

func (s *Session) Write(ctx context.Context, b []byte) error {
	write, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.conn.Write(write, websocket.MessageText, b)
}

// An unverified or slow handshake cannot evict the active session. The
// welcome is the first frame and the handover serializes with both reads
// and sends for this node only.
func (h *Hub) Install(ctx context.Context, conn connection, identity Identity, welcome []byte) (*Session, error) {
	key, _ := h.nodes.LoadOrStore(identity.Node, &slot{})
	stats, _ := h.endpoints.LoadOrStore(identity.Endpoint, &counters{})
	s := &Session{Identity: identity, conn: conn, slot: key.(*slot), counter: stats.(*counters)}
	s.slot.Lock()
	if err := s.Write(ctx, welcome); err != nil {
		s.slot.Unlock()
		return nil, err
	}
	old := s.slot.active
	if old != nil {
		old.counter.owner.CompareAndSwap(old, nil)
	}
	s.slot.active = s
	s.counter.at.Store(time.Now().UnixMilli())
	s.counter.attempts.Add(1)
	s.counter.heartbeat.Store(0)
	displaced := s.counter.owner.Swap(s)
	s.slot.Unlock()
	if old != nil {
		_ = old.conn.CloseNow()
	}
	if displaced != nil && displaced != old {
		_ = displaced.conn.CloseNow()
	}
	return s, nil
}

func (s *Session) Release() {
	s.slot.Lock()
	if s.slot.active == s {
		s.slot.active = nil
		if s.counter.owner.CompareAndSwap(s, nil) {
			s.counter.at.Store(time.Now().UnixMilli())
		}
	}
	s.slot.Unlock()
	_ = s.conn.CloseNow()
}

func (s *Session) Heartbeat() { s.counter.heartbeat.Store(time.Now().UnixMilli()) }
func (s *Session) Receive(fn func() error) error {
	s.slot.RLock()
	defer s.slot.RUnlock()
	if s.slot.active != s || s.counter.owner.Load() != s {
		return errors.New("superseded session")
	}
	err := fn()
	if err == nil {
		s.counter.received.Add(1)
	} else {
		s.counter.rejected.Add(1)
	}
	return err
}

func (h *Hub) current(endpoint string) *Session {
	stats, ok := h.endpoints.Load(endpoint)
	if !ok {
		return nil
	}
	return stats.(*counters).owner.Load()
}

func (h *Hub) Verify(src device.Source) bool {
	s := h.current(src.Endpoint)
	return s != nil && s.Generation == src.Generation && s.CredentialVersion == src.CredentialVersion && s.External == src.External && s.Revision == src.Revision && s.Grants[Scope{src.Capability, src.Version, src.Purpose, src.RouteRevision}]
}

func (h *Hub) Send(ctx context.Context, c device.Command) (device.Delivery, error) {
	s := h.current(c.Endpoint)
	if s == nil {
		return device.Delivery{}, device.ErrNotSent
	}
	s.slot.RLock()
	defer s.slot.RUnlock()
	if s.slot.active != s || s.counter.owner.Load() != s || s.CredentialVersion != c.CredentialVersion || s.External != c.External || s.Revision != c.Revision || !s.Grants[Scope{c.Capability, c.Version, "DISPATCH", c.RouteRevision}] || ctx.Err() != nil || c.Deadline <= time.Now().UnixMilli() {
		return device.Delivery{}, device.ErrNotSent
	}
	// Successful socket writes give no guarantee of peer acknowledgement.
	return device.Delivery{}, s.Write(ctx, c.Packet)
}

func (h *Hub) Stop() {
	h.endpoints.Range(func(_, v any) bool {
		if s := v.(*counters).owner.Load(); s != nil {
			_ = s.conn.CloseNow()
		}
		return true
	})
}
