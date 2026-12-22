package bootstrap

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/Yui100901/veyops/internal/control"
)

// A separate TLS listener avoids trusting forwarded scheme headers, and
// avoids exposing any management endpoint on the device network.
func serveDevices(ctx context.Context, api *control.API) (<-chan error, func(), error) {
	addr, cert, key := os.Getenv("VEYOPS_WSS_ADDR"), os.Getenv("VEYOPS_WSS_CERT"), os.Getenv("VEYOPS_WSS_KEY")
	if addr == "" && cert == "" && key == "" {
		return nil, func() {}, nil
	}
	if addr == "" || cert == "" || key == "" {
		return nil, nil, errors.New("set VEYOPS_WSS_ADDR, VEYOPS_WSS_CERT and VEYOPS_WSS_KEY together")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, nil, errors.New("unable to load WSS TLS key pair")
	}
	listener, err := tls.Listen("tcp", addr, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}})
	if err != nil {
		return nil, nil, err
	}
	parent, cancel := context.WithCancel(ctx)
	srv := &http.Server{Handler: api.DeviceListener(), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return parent }}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener); close(done) }()
	return done, func() {
		cancel()
		_ = srv.Close()
		api.StopDeviceSockets()
		<-done
	}, nil
}
