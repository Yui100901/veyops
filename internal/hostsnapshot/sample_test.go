package hostsnapshot

import (
	"github.com/moby/moby/api/types/container"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestPartialSample(t *testing.T) {
	sample, err := Parse([]byte(`{"intervalMs":501,"cpu":[{"pid":1,"startTicks":7,"name":"sys","value":40,"runtime":"nginx.service"}],"rss":"unavailable","ports":[{"protocol":"tcp","address":"::1","port":80,"owner":{"pid":-1}}],"notes":[]}`))
	if err != nil || len(sample.CPU) != 1 || len(sample.RSS) != 0 || len(sample.Ports) != 1 || sample.Ports[0].Owner != nil || !slices.Contains(sample.Notes, "PROCESS_PARTIAL") || !slices.Contains(sample.Notes, "OWNER_PARTIAL") {
		t.Fatalf("%+v %v", sample, err)
	}
	sample.Containers([]container.Summary{{ID: strings.Repeat("a", 64), Names: []string{"/web"}, Ports: []container.PortSummary{{PrivatePort: 80, Type: "tcp"}, {PrivatePort: 443, PublicPort: 8443, Type: "tcp", IP: netip.MustParseAddr("::1")}}}})
	if len(sample.Docker) != 2 || sample.Docker[0].Address != nil || sample.Docker[0].Port != nil || *sample.Docker[1].Port != 8443 || *sample.Docker[1].Address != "::1" {
		t.Fatal(sample.Docker)
	}
	if _, err := Parse([]byte(`{"intervalMs":0}`)); err == nil {
		t.Fatal("no sampling interval")
	}
}
