package addressprobe

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
)

//go:embed remote.py
var RemoteProgram string

func RemoteArgument(raw string) (string, bool) {
	u, host := destination(raw)
	if u == nil {
		return "", false
	}
	if ip, e := netip.ParseAddr(host); e == nil && !permitted(ip) {
		return "", false
	}
	return base64.StdEncoding.EncodeToString([]byte(u.String())), true
}

func RemoteResult(raw, endpoint string) (Result, bool) {
	var r Result
	if len(raw) > 4096 || json.Unmarshal([]byte(raw), &r) != nil || r.Latency < 0 || r.Latency > 60000 {
		return r, false
	}
	secure := strings.HasPrefix(endpoint, "https:")
	if r.Expiry != nil && (!secure || *r.Expiry <= 0 || r.Category == "TLS") {
		return r, false
	}
	switch r.Status {
	case "UP":
		if r.Category != "OK" || r.HTTP == nil || *r.HTTP < 200 || *r.HTTP >= 400 {
			return r, false
		}
	case "DOWN":
		if r.HTTP != nil {
			if r.Category != "HTTP" || (*r.HTTP != 101 && (*r.HTTP < 400 || *r.HTTP > 599)) {
				return r, false
			}
		} else if r.Category != "NETWORK" && r.Category != "TIMEOUT" && !(secure && r.Category == "TLS") {
			return r, false
		}
	case "UNKNOWN":
		if r.Category != "POLICY" || r.HTTP != nil {
			return r, false
		}
	default:
		return r, false
	}
	phases := []string{"DNS", "TCP", "TLS", "HTTP"}
	if r.Trace.Stage != nil && !slices.Contains(phases, *r.Trace.Stage) || len(r.Trace.Addresses) > 16 {
		return r, false
	}
	ips := slices.Clone(r.Trace.Addresses)
	if r.Trace.ConnectedIP != nil {
		ips = append(ips, *r.Trace.ConnectedIP)
	}
	for _, ip := range ips {
		if _, e := netip.ParseAddr(ip); e != nil {
			return r, false
		}
	}
	for phase, d := range r.Trace.Durations {
		if !slices.Contains(phases, phase) || d < 0 || d > 60000 {
			return r, false
		}
	}
	return r, true
}
