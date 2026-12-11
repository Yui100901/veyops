// Package addressprobe checks one service URL from the manager's network.
package addressprobe

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

type Trace struct {
	Addresses   []string         `json:"addresses"`
	ConnectedIP *string          `json:"connectedIp"`
	Stage       *string          `json:"stage"`
	Durations   map[string]int64 `json:"durations"`
}
type Result struct {
	Status   string `json:"status"`
	Category string `json:"category"`
	HTTP     *int   `json:"httpStatus"`
	Expiry   *int64 `json:"certExpiresAt"`
	Latency  int64  `json:"latencyMs"`
	Trace    Trace  `json:"trace"`
}
type network struct {
	lookup    func(context.Context, string, string) ([]netip.Addr, error)
	dial      func(context.Context, string, string) (net.Conn, error)
	tlsConfig *tls.Config
}

var denied = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("224.0.0.0/3"), netip.MustParsePrefix("100.100.100.200/32"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("fd00:ec2::/64"), netip.MustParsePrefix("fd20:ce::254/128"),
}
var v6Global = netip.MustParsePrefix("2000::/3")
var v6Local = netip.MustParsePrefix("fc00::/7")

func permitted(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" || a.Is6() && !v6Global.Contains(a) && !v6Local.Contains(a) {
		return false
	}
	for _, p := range denied {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func Check(ctx context.Context, raw string) Result {
	n := network{net.DefaultResolver.LookupNetIP, (&net.Dialer{Timeout: 2 * time.Second}).DialContext, &tls.Config{MinVersion: tls.VersionTLS12}}
	return n.check(ctx, raw)
}
func (n network) check(ctx context.Context, raw string) (r Result) {
	started := time.Now()
	stageStart := started
	r.Status = "UNKNOWN"
	r.Category = "POLICY"
	r.Trace.Addresses = []string{}
	r.Trace.Durations = map[string]int64{}
	advance := func(stage string) {
		if r.Trace.Stage != nil {
			r.Trace.Durations[*r.Trace.Stage] = time.Since(stageStart).Milliseconds()
		}
		stageStart = time.Now()
		if stage == "" {
			r.Trace.Stage = nil
		} else {
			r.Trace.Stage = &stage
		}
	}
	defer func() {
		r.Latency = time.Since(started).Milliseconds()
		if r.Trace.Stage != nil {
			r.Trace.Durations[*r.Trace.Stage] = time.Since(stageStart).Milliseconds()
		}
	}()
	u, host := destination(raw)
	if u == nil {
		return
	}
	var err error
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	fail := func(err error, category string) {
		r.Status = "DOWN"
		r.Category = category
		var timed net.Error
		if ctx.Err() != nil || errors.As(err, &timed) && timed.Timeout() {
			r.Category = "TIMEOUT"
		}
	}
	var ips []netip.Addr
	if literal, e := netip.ParseAddr(host); e == nil {
		ips = []netip.Addr{literal}
	} else {
		advance("DNS")
		ips, err = n.lookup(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			fail(err, "NETWORK")
			return
		}
		for i, ip := range ips {
			ips[i] = ip.Unmap()
		}
	}
	for _, ip := range ips {
		if !permitted(ip) {
			return
		}
	}
	ips = ips[:min(16, len(ips))]
	if r.Trace.Stage != nil {
		for _, ip := range ips {
			r.Trace.Addresses = append(r.Trace.Addresses, ip.String())
		}
	}
	advance("TCP")
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	var conn net.Conn
	for _, ip := range ips {
		conn, err = n.dial(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			peer := ip.String()
			r.Trace.ConnectedIP = &peer
			break
		}
	}
	if err != nil {
		fail(err, "NETWORK")
		return
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	socket := conn
	stop := context.AfterFunc(ctx, func() { socket.Close() })
	defer stop()
	if u.Scheme == "https" {
		advance("TLS")
		cfg := n.tlsConfig.Clone()
		cfg.ServerName = host
		secure := tls.Client(conn, cfg)
		if err = secure.HandshakeContext(ctx); err != nil {
			fail(err, "TLS")
			return
		}
		expiry := secure.ConnectionState().PeerCertificates[0].NotAfter.UnixMilli()
		r.Expiry = &expiry
		conn = secure
	}
	advance("HTTP")
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		fail(err, "NETWORK")
		return
	}
	req.Close = true
	req.Header.Set("User-Agent", "VeyOps-Address-Probe/1")
	if err = req.Write(conn); err != nil {
		fail(err, "NETWORK")
		return
	}
	reader := bufio.NewReader(io.LimitReader(conn, 16<<10))
	for i := 0; i < 8; i++ {
		resp, e := http.ReadResponse(reader, req)
		if e != nil {
			fail(e, "NETWORK")
			return
		}
		// Only headers are sampled. Closing the socket discards the body.
		code := resp.StatusCode
		if code < 200 && code != 101 {
			continue
		}
		r.HTTP = &code
		if code >= 200 && code < 400 {
			r.Status = "UP"
			r.Category = "OK"
		} else {
			r.Status = "DOWN"
			r.Category = "HTTP"
		}
		advance("")
		return
	}
	fail(nil, "NETWORK")
	return
}

func destination(raw string) (*url.URL, string) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "metadata.google.internal" || host == "instance-data.ec2.internal" || u.Port() == "0" {
		return nil, ""
	}
	return u, host
}
