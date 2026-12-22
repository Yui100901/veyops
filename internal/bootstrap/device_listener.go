package bootstrap

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/control"
)

// A separate TLS listener avoids trusting forwarded scheme headers, and
// avoids exposing any management endpoint on the device network.
func serveDevices(ctx context.Context, api *control.API) (<-chan error, func(), error) {
	var mu sync.Mutex
	var stop func()
	done := make(chan error, 1)
	api.SetDeviceListener = func(enabled bool) error {
		mu.Lock()
		defer mu.Unlock()
		if !enabled {
			if stop != nil {
				stop()
				stop = nil
			}
			return nil
		}
		if stop != nil {
			return nil
		}
		closeListener, err := listenDevices(ctx, api, done)
		if err != nil {
			return err
		}
		stop = closeListener
		return nil
	}
	if api.Plan.Receipt("wss") {
		if err := api.SetDeviceListener(true); err != nil {
			return nil, nil, err
		}
	}
	return done, func() { _ = api.SetDeviceListener(false) }, nil
}

func listenDevices(ctx context.Context, api *control.API, done chan<- error) (func(), error) {
	addr, cert, key := os.Getenv("VEYOPS_WSS_ADDR"), os.Getenv("VEYOPS_WSS_CERT"), os.Getenv("VEYOPS_WSS_KEY")
	if addr == "" && cert == "" && key == "" {
		return nil, nil
	}
	if addr == "" || cert == "" || key == "" {
		return nil, errors.New("set VEYOPS_WSS_ADDR, VEYOPS_WSS_CERT and VEYOPS_WSS_KEY together")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return nil, errors.New("unable to load WSS TLS key pair")
	}
	listener, err := tls.Listen("tcp", addr, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}})
	if err != nil {
		return nil, err
	}
	parent, cancel := context.WithCancel(ctx)
	srv := &http.Server{Handler: api.DeviceListener(), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return parent }}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case done <- err:
			default:
			}
		}
	}()
	return func() {
		cancel()
		_ = srv.Close()
		api.StopDeviceSockets()
		<-stopped
	}, nil
}
