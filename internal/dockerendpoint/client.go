// Package dockerendpoint binds official Docker clients to one explicitly selected SSH socket.
package dockerendpoint

import (
	"context"
	"errors"
	"github.com/Yui100901/docker-manager/sdk/engine"
	moby "github.com/moby/moby/client"
	"net"
	"path"
	"strings"
	"time"
)

type Dial func(context.Context, string, string) (net.Conn, error)

func Open(socket string, dial Dial) (*moby.Client, error) {
	return OpenTimeout(socket, dial, 15*time.Second)
}

func OpenTimeout(socket string, dial Dial, timeout time.Duration) (*moby.Client, error) {
	if !path.IsAbs(socket) || path.Clean(socket) != socket || strings.ContainsAny(socket, "?#\x00") {
		return nil, errors.New("invalid Docker socket")
	}
	return engine.New(engine.Options{Host: "unix://" + socket, DialContext: dial, Timeout: timeout})
}
