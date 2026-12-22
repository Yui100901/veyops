package main

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/mochi-mqtt/server/v2/listeners"
)

// The lab binds exactly one listener and enforces the configured path.
type wsListener struct {
	config   listeners.Config
	listener net.Listener
	server   http.Server
	path     string
}

func (w *wsListener) ID() string       { return w.config.ID }
func (w *wsListener) Protocol() string { return "wss" }
func (w *wsListener) Address() string  { return w.listener.Addr().String() }
func (w *wsListener) Init(*slog.Logger) error {
	l, e := tls.Listen("tcp", w.config.Address, w.config.TLSConfig)
	if e != nil {
		return e
	}
	w.listener = l
	w.server.ReadHeaderTimeout = 4 * time.Second
	return nil
}
func (w *wsListener) Serve(accept listeners.EstablishFn) {
	w.server.Handler = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != w.path || r.URL.RawQuery != "" {
			http.NotFound(rw, r)
			return
		}
		s, err := websocket.Accept(rw, r, &websocket.AcceptOptions{Subprotocols: []string{"mqtt"}})
		if err != nil {
			return
		}
		defer s.CloseNow()
		if s.Subprotocol() != "mqtt" {
			return
		}
		conn := websocket.NetConn(context.Background(), s, websocket.MessageBinary)
		s.SetReadLimit(64 << 10)
		_ = accept(w.ID(), conn)
	})
	_ = w.server.Serve(w.listener)
}
func (w *wsListener) Close(closeClients listeners.CloseFn) {
	_ = w.server.Close()
	closeClients(w.ID())
}
