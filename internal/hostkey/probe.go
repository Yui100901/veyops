package hostkey

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"golang.org/x/crypto/ssh"
	"net"
	"strings"
	"time"
)

func Equal(a, b string) bool {
	decode := func(s string) string {
		if v, ok := strings.CutPrefix(s, "SHA256:"); ok {
			b, e := base64.RawStdEncoding.DecodeString(strings.TrimRight(v, "="))
			if e == nil && len(b) == 32 {
				return hex.EncodeToString(b)
			}
			return ""
		}
		return strings.ToLower(s)
	}
	x := decode(a)
	return len(x) == 64 && x == decode(b)
}

// Observe ends the handshake in the host-key callback, before offering any credential.
func Observe(ctx context.Context, address string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var d net.Dialer
	c, e := d.DialContext(ctx, "tcp", address)
	if e != nil {
		return "", "", e
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	var fp, alg string
	observed := errors.New("host key observed")
	client, _, _, e := ssh.NewClientConn(c, address, &ssh.ClientConfig{User: "host-key-probe", HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
		fp = ssh.FingerprintSHA256(k)
		alg = k.Type()
		return observed
	}})
	if client != nil {
		client.Close()
	}
	if fp != "" {
		return fp, alg, nil
	}
	return "", "", e
}
