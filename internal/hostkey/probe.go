package hostkey

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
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

// NextAlgorithms removes the rejected key type. Retrying only secure alternatives
// lets a fingerprint survive a change in the client's algorithm preference.
func NextAlgorithms(current []string, rejected string) []string {
	if current == nil {
		current = ssh.SupportedAlgorithms().HostKeys
	}
	next := slices.DeleteFunc(slices.Clone(current), func(alg string) bool {
		switch rejected {
		case ssh.KeyAlgoRSA:
			return alg == ssh.KeyAlgoRSASHA256 || alg == ssh.KeyAlgoRSASHA512 || alg == rejected
		case ssh.CertAlgoRSAv01:
			return alg == ssh.CertAlgoRSASHA256v01 || alg == ssh.CertAlgoRSASHA512v01 || alg == rejected
		}
		return alg == rejected
	})
	if len(next) >= len(current) {
		return nil
	}
	return next
}

// Observe ends the handshake before authentication. If the pinned key is
// unavailable, show the same first key that a new server would offer.
func Observe(ctx context.Context, address, expected string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	first, kind, err := observeOne(ctx, address, nil)
	if err != nil || expected == "" || Equal(first, expected) {
		return first, kind, err
	}
	for algs := NextAlgorithms(nil, kind); len(algs) != 0; {
		fp, alg, err := observeOne(ctx, address, algs)
		if err != nil {
			if ctx.Err() != nil {
				return "", "", ctx.Err()
			}
			break
		}
		if Equal(fp, expected) {
			return fp, alg, nil
		}
		algs = NextAlgorithms(algs, alg)
	}
	return first, kind, nil
}

func observeOne(ctx context.Context, address string, algorithms []string) (string, string, error) {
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
	client, _, _, e := ssh.NewClientConn(c, address, &ssh.ClientConfig{User: "host-key-probe", HostKeyAlgorithms: algorithms, HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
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
