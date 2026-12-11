package control

import (
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"
)

// * represents a daemon-selected host address. Explicit wildcard addresses
// match addresses in their own family. Only Engine-published ports are observed.
type publishedPort struct {
	addr        netip.Addr
	first, last uint64
	protocol    string
}

func parsePublishedPort(name string) (publishedPort, bool) {
	endpoint, protocol, ok := strings.Cut(name, "/")
	if !ok || (protocol != "tcp" && protocol != "udp" && protocol != "sctp") {
		return publishedPort{}, false
	}
	host, ports, err := net.SplitHostPort(endpoint)
	if err != nil {
		return publishedPort{}, false
	}
	var addr netip.Addr
	if host != "*" {
		addr, err = netip.ParseAddr(host)
		if err != nil || addr.Zone() != "" {
			return publishedPort{}, false
		}
		addr = addr.Unmap()
	}
	start, end, ranged := strings.Cut(ports, "-")
	first, err := strconv.ParseUint(start, 10, 16)
	if err != nil || first == 0 {
		return publishedPort{}, false
	}
	last := first
	if ranged {
		last, err = strconv.ParseUint(end, 10, 16)
		if err != nil || last < first {
			return publishedPort{}, false
		}
	}
	return publishedPort{addr, first, last, protocol}, true
}

func (p publishedPort) overlaps(b container.PortSummary) bool {
	if p.protocol != b.Type || uint64(b.PublicPort) < p.first || uint64(b.PublicPort) > p.last {
		return false
	}
	addr := b.IP.Unmap()
	return !p.addr.IsValid() || !addr.IsValid() || (p.addr.Is4() == addr.Is4() && (p.addr.IsUnspecified() || addr.IsUnspecified() || p.addr == addr))
}

func packagePublishedPorts(inspect container.InspectResponse) []string {
	result := []string{}
	if inspect.HostConfig != nil {
		for port, bindings := range inspect.HostConfig.PortBindings {
			for _, binding := range bindings {
				if binding.HostPort == "" || binding.HostPort == "0" {
					continue
				}
				host := "*"
				if binding.HostIP.IsValid() {
					host = binding.HostIP.String()
				}
				result = append(result, net.JoinHostPort(host, binding.HostPort)+"/"+string(port.Proto()))
			}
		}
	}
	sort.Strings(result)
	return result
}
