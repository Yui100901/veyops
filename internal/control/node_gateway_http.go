package control

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/go-chi/chi/v5"
)

const gatewayPacketLimit = 32 << 10

// Private ranges are intentional (on-premises gateways). Connect only to
// the operator-approved IP. Never resolve the hostname or use a proxy.
var gatewayHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,251}[A-Za-z0-9]$`)

func gatewayEndpoint(origin, address string) (string, string, error) {
	invalid := reject(400, "网关需填写 HTTPS 源站和固定的单播 IP，不得包含路径、认证信息、查询或本地保留地址")
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Zone() != "" || ip.Is4In6() || !ip.IsGlobalUnicast() || address == "100.100.100.200" || address == "168.63.129.16" || ip.String() == "fd00:ec2::254" || ip.Is4() && ip.As4()[0] == 0 {
		return "", "", invalid
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || origin != "https://"+u.Host || strings.HasSuffix(u.Host, ":") {
		return "", "", invalid
	}
	host := u.Hostname()
	if literal, e := netip.ParseAddr(host); e == nil {
		if literal != ip {
			return "", "", invalid
		}
	} else if !gatewayHost.MatchString(host) || strings.Contains(host, "..") || strings.EqualFold(host, "localhost") {
		return "", "", invalid
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", "", invalid
	}
	return host, net.JoinHostPort(address, port), nil
}

func (q *request) gatewayKey(id string) (string, string, error) {
	var env secrets.Envelope
	e := q.row("select ciphertext,nonce,auth_tag from credentials where id=? and status='ACTIVE' and type='API_KEY'", id).Scan(&env.Ciphertext, &env.Nonce, &env.Tag)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return "", "", e
	}
	invalid := reject(409, "请使用有效且独立的网关 API Key")
	if e != nil || q.api.Vault == nil {
		return "", "", invalid
	}
	data, e := q.api.Vault.Open(env)
	key := data["apiKey"]
	if e != nil || len(key) == 0 || len(key) > 4096 || isNodeBearer(key) || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return "", "", invalid
	}
	return key, env.Nonce, nil
}

// The zero value uses the system trust store and a real network dialer.
// Tests inject a private root and a dialer pointing at an isolated TLS peer.
type gatewayClient struct {
	roots   *x509.CertPool
	dial    func(context.Context, string, string) (net.Conn, error)
	timeout time.Duration
}
type gatewayConnection struct{ origin, address, key string }

func (c gatewayClient) exchange(ctx context.Context, g gatewayConnection, body []byte) ([]byte, error) {
	host, pinned, e := gatewayEndpoint(g.origin, g.address)
	if e != nil {
		return nil, e
	}
	if len(body) > gatewayPacketLimit {
		return nil, reject(413, "网关请求过大")
	}
	method, path := http.MethodGet, "/health"
	if body != nil {
		method, path = http.MethodPost, "/actions"
	}
	req, err := http.NewRequestWithContext(ctx, method, g.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, reject(400, "网关请求无效")
	}
	req.Header.Set("Authorization", "Bearer "+g.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	dial := c.dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	tr := &http.Transport{
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: c.roots},
		DialContext:     func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx, "tcp", pinned) },
	}
	defer tr.CloseIdleConnections()
	timeout := c.timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	client := http.Client{Transport: tr, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	// Never return arbitrary network errors or response bodies to the user.
	if err != nil {
		return nil, reject(502, "网关连接失败，请核对固定地址、证书与超时设置")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || resp.Header.Get("Content-Encoding") != "" {
		return nil, reject(502, "网关拒绝请求或返回了不支持的响应")
	}
	result, err := io.ReadAll(io.LimitReader(resp.Body, gatewayPacketLimit+1))
	if err != nil || len(result) > gatewayPacketLimit {
		return nil, reject(502, "网关响应超时、不完整或超出大小限制")
	}
	return result, nil
}

func testNodeGateway(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	var g gatewayConnection
	var revision int64
	_, e := q.write(admin, false, func(q *request) (any, error) {
		o, e := q.nodeBody("expectedRevision")
		if e != nil {
			return nil, e
		}
		if e = q.graphLock(); e != nil {
			return nil, e
		}
		var key string
		e = q.row("select origin,address,credential_id,revision from node_gateways where id=? and status='ACTIVE'", id).Scan(&g.origin, &g.address, &key, &revision)
		if errors.Is(e, sql.ErrNoRows) {
			return nil, reject(409, "网关不存在或已停用")
		}
		if e != nil {
			return nil, e
		}
		if e = nodeRevision(o, revision); e != nil {
			return nil, e
		}
		if g.key, _, e = q.gatewayKey(key); e != nil {
			return nil, e
		}
		if e = q.nodeRate("health/"+id, 10); e != nil {
			return nil, e
		}
		return nil, q.audit("node.gateway.test", "node-gateway", id, object{"revision": revision})
	})
	if e != nil {
		return nil, e
	}
	_, err := q.api.gateway.exchange(q.Context(), g, nil)
	if err != nil {
		return nil, err
	}
	return object{"connected": true, "revision": revision}, nil
}
