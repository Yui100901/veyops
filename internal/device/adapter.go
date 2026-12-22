// Package device defines transport boundaries. Adapters know about packets
// and endpoint identities, never about SQL transactions, task states, users
// or deciding which other target should receive a command.
package device

import (
	"context"
	"errors"
	"slices"
)

// ErrNotSent is valid only when no byte of a command could have been
// submitted, for example when there is no usable session before a write.
var ErrNotSent = errors.New("command not submitted")

type Source struct {
	Capability, Purpose          string
	Version                      int
	RouteRevision                int64
	Kind                         string // optional frame type guaranteed by the transport, e.g. topic
	Protocol, Endpoint, External string
	Revision                     int64
	Retained, Historical         bool
	// Present for session transports. A stale generation cannot attribute a
	// message to its successor.
	Generation        string
	CredentialVersion string
}

type Command struct {
	Capability                      string
	Version                         int
	RouteRevision                   int64
	Endpoint, External, OperationID string
	Revision, Deadline              int64
	Packet                          []byte
	CredentialVersion               string
}
type Delivery struct {
	// A transport acknowledgement never means that an operation succeeded.
	Acknowledged bool
	// Only the legacy HTTPS gateway supplies a synchronous business reply.
	Reply []byte
}
type Receiver func(context.Context, Source, []byte) error

// Capabilities are deliberately optional. SSH delegates to the original
// command queue. MQTT subscribes, whereas native clients connect inbound.
type Adapter struct {
	Module    string
	Purposes  []string
	Probe     func(context.Context, string) error
	Collect   func(context.Context, Source) error
	Subscribe func(context.Context, Receiver) error
	Send      func(context.Context, Command) (Delivery, error)
	Available func(node, endpoint, external string) bool
	Verify    func(Source) bool
	Health    func(string) string
}

func (a Adapter) Allows(purpose string) bool { return slices.Contains(a.Purposes, purpose) }

type Registry map[string]Adapter

func (r Registry) Register(protocol string, adapter Adapter) error {
	if _, ok := r[protocol]; ok || protocol == "" || adapter.Module == "" || len(adapter.Purposes) == 0 {
		return errors.New("invalid or duplicate protocol")
	}
	for i, p := range adapter.Purposes {
		if slices.Contains(adapter.Purposes[:i], p) || !slices.Contains([]string{"REPORT", "RECEIPT", "DISPATCH"}, p) {
			return errors.New("invalid or duplicate endpoint purpose")
		}
	}
	adapter.Purposes = slices.Clone(adapter.Purposes)
	r[protocol] = adapter
	return nil
}
