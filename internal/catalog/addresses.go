package catalog

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/net/idna"
)

var hostPattern = regexp.MustCompile(`^[\pL\pN.-]+$`)

func resolved(r Row) string {
	return ResolveServiceAddress(str(r["url"]), str(r["bindingId"]), str(r["binding"]), str(r["host"]))
}

// ResolveServiceAddress applies a service link binding using the current server host.
func ResolveServiceAddress(saved, bindingID, binding, serverHost string) string {
	if _, err := uuid.Parse(bindingID); err != nil {
		return saved
	}
	var b struct {
		Protocol, Host, Path string
		Port                 int
		ExternalPort         *int
	}
	if json.Unmarshal([]byte(binding), &b) != nil || b.Port < 1 || b.Port > 65535 || (b.Protocol != "http" && b.Protocol != "https") {
		return saved
	}
	if len(b.Host) > 253 || len(b.Path) > 1024 {
		return saved
	}
	host := strings.TrimSpace(b.Host)
	if host == "" {
		host = serverHost
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if net.ParseIP(host) == nil {
		if !hostPattern.MatchString(host) {
			return saved
		}
		var err error
		host, err = idna.Lookup.ToASCII(host)
		if err != nil {
			return saved
		}
	}
	host = strings.ToLower(host)
	port := b.Port
	if b.ExternalPort != nil {
		port = *b.ExternalPort
	}
	if port < 1 || port > 65535 {
		return saved
	}
	if (b.Protocol == "http" && port == 80) || (b.Protocol == "https" && port == 443) {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	} else {
		host = net.JoinHostPort(host, str(port))
	}
	path := b.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") || strings.ContainsFunc(path, func(c rune) bool { return c < 32 }) {
		return saved
	}
	u := url.URL{Scheme: b.Protocol, Host: host, Path: path}
	if decoded, e := url.PathUnescape(path); e == nil {
		u.Path = decoded
		u.RawPath = path
	}
	return u.String()
}
func (s Reader) links(ctx context.Context, services []Row) (map[string][]Row, error) {
	out := map[string][]Row{}
	if len(services) == 0 {
		return out, nil
	}
	q := `select a.service_id as sid,a.id,a.name,a.url,a.binding_server_id as "bindingId",a.binding_json as binding,h.host,
 p.enabled,p.revision,p.server_id as "serverId",p.current_json as observation,p.certificate_days as days,loc.name as location
 from service_addresses a left join servers h on h.id=a.binding_server_id left join address_probes p on p.address_id=a.id left join servers loc on loc.id=p.server_id
 where a.service_id in (select value from ` + s.values("@ids") + `) order by a.service_id,a.position,a.id`
	rows, err := s.query(ctx, s.Bind(q, "ids"), packed(services, "id"))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		link := Row{"id": r["id"], "name": r["name"], "url": resolved(r)}
		if p := AddressProbe(r, link["url"]); p != nil {
			link["probe"] = p
		}
		id := str(r["sid"])
		out[id] = append(out[id], link)
	}
	return out, nil
}
func list(m map[string][]Row, key any) []Row {
	if r := m[str(key)]; r != nil {
		return r
	}
	return []Row{}
}

// AddressProbe formats the last observation against the currently resolved address.
func AddressProbe(r Row, href any) Row {
	if number(r["enabled"]) == 1 && r["revision"] != nil && r["days"] != nil {
		p := Row{"status": "PENDING", "category": nil, "httpStatus": nil, "latencyMs": nil, "certExpiresAt": nil, "checkedAt": nil, "lastSuccessAt": nil, "failureSince": nil}
		var prev Row
		if json.Unmarshal([]byte(str(r["observation"])), &prev) == nil && number(prev["revision"]) == number(r["revision"]) && prev["url"] == href && prev["serverId"] == r["serverId"] {
			p = prev
		}
		p["url"] = href
		p["revision"] = r["revision"]
		p["serverId"] = r["serverId"]
		p["certificateWarningDays"] = r["days"]
		p["locationName"] = "管理端"
		if r["serverId"] != nil {
			p["locationName"] = first(r["location"], "已停用的探测位置")
		}
		return p
	}
	return nil
}
