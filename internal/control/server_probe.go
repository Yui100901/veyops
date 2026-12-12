package control

import (
	"context"
	_ "embed"
	"errors"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/go-chi/chi/v5"
)

//go:embed server_probe.sh
var serverProbe string
var loadAverage = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)? [0-9]+(?:\.[0-9]+)? [0-9]+(?:\.[0-9]+)?$`)

type probeOutput struct {
	strings.Builder
	overflow bool
}

func (b *probeOutput) Write(p []byte) (int, error) {
	n := min(len(p), 8192-b.Len())
	if n < len(p) {
		b.overflow = true
	}
	_, _ = b.Builder.Write(p[:n])
	return len(p), nil
}

type serverSample struct {
	output  string
	os      any
	metrics object
	err     error
}

func (b usageBinding) sshAddress() string {
	return net.JoinHostPort(field(b.row, "host"), strconv.FormatInt(b.row["port"].(int64), 10))
}

func probeBoundServer(ctx context.Context, b usageBinding, v *secrets.Vault) serverSample {
	r := b.row
	failure := func(err error) serverSample { return serverSample{err: err} }
	if v == nil {
		return failure(errors.New("凭据不可用"))
	}
	values, err := v.Open(secrets.Envelope{Ciphertext: field(r, "ciphertext"), Nonce: field(r, "nonce"), Tag: field(r, "auth_tag")})
	if err != nil {
		return failure(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	endpoint := transport.Endpoint{Address: b.sshAddress(), User: field(r, "username"), Fingerprint: field(r, "host_key_fingerprint")}
	client, _, err := transport.Dial(ctx, endpoint, values)
	if err != nil {
		return failure(err)
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return failure(err)
	}
	defer session.Close()
	var out probeOutput
	session.Stdout = &out
	if err = session.Run(serverProbe); err != nil {
		return failure(err)
	}
	text := out.String()
	var sensitive []string
	for _, value := range values {
		if value != "" {
			sensitive = append(sensitive, value)
		}
	}
	slices.SortFunc(sensitive, func(a, b string) int { return len(b) - len(a) })
	for _, value := range sensitive {
		text = strings.ReplaceAll(text, value, "[REDACTED]")
	}
	return summarizeServer(text)
}
func summarizeServer(text string) serverSample {
	s := serverSample{output: text}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	markers := map[string]string{}
	for _, line := range lines {
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.HasPrefix(key, "VEYOPS_") {
			if _, seen := markers[key]; !seen {
				markers[key] = value
			}
		}
	}
	os := strings.Trim(markers["VEYOPS_OS"], "\"")
	if os == "" {
		os = lines[0]
	}
	raw := []rune(strings.TrimSpace(os))
	if len(raw) > 0 {
		s.os = string(raw[:min(len(raw), 160)])
	}
	load := markers["VEYOPS_LOAD"]
	if !loadAverage.MatchString(load) {
		return s
	}
	metrics := object{"loadAverage": load}
	for _, group := range []struct{ marker, a, b string }{{"VEYOPS_MEM", "memoryTotalKb", "memoryAvailableKb"}, {"VEYOPS_DISK", "diskTotalKb", "diskAvailableKb"}} {
		words := strings.Split(markers[group.marker], " ")
		if len(words) != 2 {
			return s
		}
		for i, k := range []string{group.a, group.b} {
			v, err := strconv.ParseUint(words[i], 10, 53)
			if err != nil {
				return s
			}
			metrics[k] = v
		}
	}
	s.metrics = metrics
	return s
}
func (q *request) recordSample(id string, t int64, s serverSample) error {
	status := "ONLINE"
	details := object{"checkedAt": t, "osType": s.os}
	var err error
	if s.err != nil {
		status = "OFFLINE"
		if errors.Is(s.err, transport.ErrChangedHostKey) {
			details["reason"] = "HOST_KEY_MISMATCH"
		}
		_, err = q.exec("update servers set status=?,last_checked_at=? where id=?", status, t, id)
	} else {
		if s.metrics != nil {
			details["metrics"] = s.metrics
		}
		_, err = q.exec("update servers set status=?,os_type=?,last_checked_at=? where id=?", status, s.os, t, id)
	}
	if err != nil {
		return err
	}
	details["status"] = status
	return q.audit("server.test", "server", id, details)
}
func (a *API) serverTest(q *request) (any, error) {
	id := chi.URLParam(q.Request, "id")
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	defer cancel()
	server, e := q.server(id)
	if e != nil {
		return nil, e
	}
	addr := net.JoinHostPort(field(server, "host"), strconv.FormatInt(server["port"].(int64), 10))
	release, e := a.Connections.Acquire(ctx, addr, false)
	if e != nil {
		return nil, reject(503, "连接检查繁忙")
	}
	defer release()
	select {
	case a.probeSlots <- struct{}{}:
		defer func() { <-a.probeSlots }()
	case <-ctx.Done():
		return nil, reject(503, "连接检查繁忙")
	}
	cid := field(server, "credentialId")
	before, e := q.checkBinding(cid, "server", id)
	if e != nil {
		return nil, e
	}
	if before.sshAddress() != addr {
		return nil, reject(409, "服务器配置已变化，请重新检测")
	}
	sample := probeBoundServer(ctx, before, a.Vault)
	saved, e := q.write(operator, false, func(q *request) (any, error) {
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		current, e := q.checkBinding(cid, "server", id)
		if e != nil {
			return nil, e
		}
		s, e := q.server(id)
		if e != nil {
			return nil, e
		}
		if current.stamp != before.stamp || s["updatedAt"] != server["updatedAt"] {
			return nil, reject(409, "服务器配置或凭据已变化，请重新检测")
		}
		if e = q.recordSample(id, now(), sample); e != nil {
			return nil, e
		}
		return q.server(id)
	})
	if e != nil {
		return nil, e
	}
	if errors.Is(sample.err, transport.ErrChangedHostKey) {
		return nil, reject(409, "主机指纹已变化，请核对 SSH 指纹并重新确认")
	}
	if sample.err != nil {
		return nil, reject(400, "SSH 连接失败：请检查地址、凭据、网络及已确认的主机指纹")
	}
	return object{"success": true, "server": saved, "result": object{"exitCode": 0, "output": sample.output}}, nil
}
