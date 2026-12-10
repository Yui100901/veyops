package control

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

const hostSampleFixture = `@boot
00000000-0000-4000-8000-123456789012
@uptime
30.00 1.00
@cpu
cpu 15 2 3 100 2 4 5 6
@load
1.0 2.0 3.0
@memory
MemTotal: 200 kB
MemAvailable: 150 kB
SwapTotal: 20 kB
SwapFree: 19 kB
@disk
/dev/root 180 100 80 56% /
@mounts
1 8:1 / rw
@net
eth0: 200 0 0 0 0 0 0 0 500 0
@index
eth0 2`

func TestLinuxMetricProbe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux procfs")
	}
	output, e := exec.CommandContext(t.Context(), "sh", "-c", linuxMetricCommand).Output()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = linuxReading(string(output)); e != nil {
		t.Fatal(e)
	}
	a, e := linuxReading(hostSampleFixture)
	if e != nil {
		t.Fatal(e)
	}
	b, e := linuxReading(strings.NewReplacer("30.00", "40.00", "15 2", "25 2", "3 100", "3 110", "eth0: 200", "eth0: 300").Replace(hostSampleFixture))
	if e != nil {
		t.Fatal(e)
	}
	m := b.metrics(encode(a.hostCounters), 60)
	if m["cpuPercent"] != float64(50) || m["network"].([]object)[0]["rxBytesPerSecond"] != float64(10) {
		t.Fatal(m)
	}
}
func testHostSampling(t *testing.T, q *request, id string) {
	t.Helper()
	stamp := now() + 60000
	if _, e := q.exec("insert into monitor_hosts(server_id,enabled,next_at,lease_until,failures) values(?,1,0,0,0) on conflict(server_id) do update set next_at=0", id); e != nil {
		t.Fatal(e)
	}
	ch := make(chan []hostClaim, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() { r, e := q.api.recoveryRequest(t.Context()).dueHostSamples(stamp); ch <- r; errs <- e }()
	}
	var claimed []hostClaim
	for range 2 {
		for _, c := range <-ch {
			if c.ID == id {
				claimed = append(claimed, c)
			}
		}
		if e := <-errs; e != nil {
			t.Fatal(e)
		}
	}
	if len(claimed) != 1 {
		t.Fatalf("concurrent claims for host = %d", len(claimed))
	}
	first := claimed[0]
	r, e := q.sampleHost(t.Context(), first.Target)
	if e != nil {
		t.Fatal(e)
	}
	// Expire the original lease while its read is in flight, then collect a new sample.
	var second hostClaim
	claims, e := q.dueHostSamples(stamp + 31000)
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range claims {
		if c.ID == id {
			second = c
		}
	}
	if second.Lease == "" || first.Lease == second.Lease {
		t.Fatal("expired lease not reclaimed")
	}
	if e = q.commitHostSample(second, r, nil, stamp+31200); e != nil {
		t.Fatal(e)
	}
	if e = q.commitHostSample(first, nil, errHostReading, stamp+31300); e != nil {
		t.Fatal(e)
	}
	var count int
	var at int64
	if e = q.row("select count(*),max(at) from monitor_samples where server_id=?", id).Scan(&count, &at); e != nil || count != 1 || at != stamp+31200 {
		t.Fatal(count, at, e)
	}
}
