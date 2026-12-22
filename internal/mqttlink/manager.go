package mqttlink

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/device"
	"github.com/eclipse/paho.golang/paho"
	"github.com/google/uuid"
)

// Manager owns live sessions only. Persisted endpoint configuration and
// credentials are reconciled by the host. No command is buffered offline.
type Manager struct {
	mu      sync.RWMutex
	slots   map[string]*session
	workers sync.WaitGroup
}

type Health struct {
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Since    int64  `json:"since"`
	Attempts int    `json:"attempts"`
	Received int64  `json:"received"`
	Rejected int64  `json:"rejected"`
}

type session struct {
	endpoint   Endpoint
	cancel     context.CancelFunc
	client     *Client
	generation string
	health     Health
}

func (m *Manager) State(id string) Health {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if s := m.slots[id]; s != nil {
		return s.health
	}
	return Health{State: "OFFLINE"}
}

func (m *Manager) Verify(src device.Source) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.slots[src.Endpoint]
	return s != nil && src.Generation != "" && s.generation == src.Generation && src.Revision == s.endpoint.Revision && src.CredentialVersion == s.endpoint.CredentialVersion
}

func (m *Manager) Send(ctx context.Context, c device.Command) (device.Delivery, error) {
	m.mu.RLock()
	s := m.slots[c.Endpoint]
	if s == nil || s.client == nil || s.endpoint.Revision != c.Revision || s.endpoint.CredentialVersion != c.CredentialVersion {
		m.mu.RUnlock()
		return device.Delivery{}, device.ErrNotSent
	}
	client, topic := s.client, s.endpoint.Topic(c.External, "COMMAND")
	m.mu.RUnlock()
	left := c.Deadline - time.Now().UnixMilli()
	if left <= 0 || ctx.Err() != nil {
		return device.Delivery{}, device.ErrNotSent
	}
	err := client.PublishFrame(ctx, topic, c.Packet, false, uint32((left+999)/1000))
	return device.Delivery{Acknowledged: err == nil}, err
}

func (m *Manager) Reconcile(ctx context.Context, wanted map[string]Endpoint, receive device.Receiver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.slots == nil {
		m.slots = map[string]*session{}
	}
	for id, s := range m.slots {
		e, ok := wanted[id]
		if !ok || s.endpoint.Revision != e.Revision || s.endpoint.CredentialVersion != e.CredentialVersion {
			delete(m.slots, id)
			s.cancel()
		}
	}
	for id, e := range wanted {
		if m.slots[id] != nil {
			continue
		}
		child, cancel := context.WithCancel(ctx)
		s := &session{endpoint: e, cancel: cancel, health: Health{State: "CONNECTING", Since: time.Now().UnixMilli()}}
		m.slots[id] = s
		m.workers.Go(func() { m.run(child, s, receive) })
	}
}

func (m *Manager) Stop() {
	m.Reconcile(context.Background(), nil, nil)
	m.workers.Wait()
}

func topics(c Config) []string {
	var v []string
	for _, kind := range []string{"REPORT", "STATE", "EVENT", "LOG", "RECEIPT", "PROGRESS"} {
		v = append(v, c.Topic("+", kind))
	}
	return v
}

func Probe(ctx context.Context, e Endpoint) error {
	timeout, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	c, err := Connect(timeout, e, "veyops-test-"+uuid.NewString(), nil)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.SubscribeTopics(timeout, topics(e.Config))
}

func (m *Manager) run(ctx context.Context, s *session, receive device.Receiver) {
	e := s.endpoint
	backoff := time.Second
	for ctx.Err() == nil {
		id := uuid.NewString()
		m.mu.Lock()
		s.health.Attempts++
		s.generation = id
		m.mu.Unlock()
		dial, cancel := context.WithTimeout(ctx, 8*time.Second)
		// The callback is serialized by Paho. Do not spawn per-packet goroutines
		// or acknowledge before validating and committing a received sample.
		c, err := Connect(dial, e, "veyops-"+id, func(p *paho.Publish) {
			ext, kind := e.Decode(p.Topic)
			src := device.Source{Protocol: "MQTT", Endpoint: e.ID, Revision: e.Revision, External: ext, Kind: kind, Retained: p.Retain, Generation: id, CredentialVersion: e.CredentialVersion}
			incoming, done := context.WithTimeout(ctx, 4*time.Second)
			ok := kind != "" && kind != "COMMAND" && receive(incoming, src, p.Payload) == nil
			done()
			m.mu.Lock()
			if ok {
				s.health.Received++
			} else {
				s.health.Rejected++
			}
			m.mu.Unlock()
		})
		if err == nil {
			err = c.SubscribeTopics(dial, topics(e.Config))
		}
		cancel()
		reason := "连接已中断"
		if err == nil {
			m.mu.Lock()
			s.health.State, s.health.Reason, s.health.Since = "ONLINE", "", time.Now().UnixMilli()
			s.client = c
			m.mu.Unlock()
			start := time.Now()
			select {
			case <-ctx.Done():
			case <-c.Done():
			}
			if time.Since(start) > 20*time.Second {
				backoff = time.Second
			}
		} else {
			reason = err.Error()
		}
		m.mu.Lock()
		s.generation = ""
		s.client = nil
		s.health.State, s.health.Reason, s.health.Since = "RECONNECTING", reason, time.Now().UnixMilli()
		m.mu.Unlock()
		if c != nil {
			c.Close()
		}
		delay := backoff + rand.N(backoff/4)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		backoff = min(30*time.Second, backoff*2)
	}
}
