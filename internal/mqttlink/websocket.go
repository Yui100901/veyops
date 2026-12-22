package mqttlink

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"
)

var ErrPath = errors.New("Broker WebSocket 路径或 mqtt 子协议不匹配")

// A short-lived dial context must not become the lifetime of the upgraded
// stream. The owner tears it down on disconnect or endpoint rotation.
type wsStream struct {
	net.Conn
	socket *websocket.Conn
}

func (w *wsStream) Close() error {
	err := w.socket.CloseNow()
	_ = w.Conn.Close()
	return err
}

func (e Endpoint) dialWebSocket(ctx context.Context) (net.Conn, error) {
	u, err := url.Parse(e.Origin)
	if err != nil || u.Scheme != "wss" || u.User != nil || u.Host == "" || e.Origin != "wss://"+u.Host || u.Hostname() != e.Host {
		return nil, ErrPath
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", e.Pinned)
		},
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, ServerName: e.Host},
		TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 5 * time.Second,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	socket, response, err := websocket.Dial(ctx, e.Origin+e.Path, &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{"mqtt"}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		var verify *tls.CertificateVerificationError
		if errors.As(err, &verify) {
			return nil, ErrTLS
		}
		if response != nil {
			return nil, ErrPath
		}
		return nil, ErrDial
	}
	if socket.Subprotocol() != "mqtt" {
		_ = socket.CloseNow()
		return nil, ErrPath
	}
	stream := websocket.NetConn(context.Background(), socket, websocket.MessageBinary)
	socket.SetReadLimit(64 << 10)
	return &wsStream{stream, socket}, nil
}
