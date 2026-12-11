package control

import (
	"github.com/google/uuid"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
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

func testManualHostRefresh(t *testing.T, q *request, id string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	path := "monitoring/servers/" + id + "/refresh"
	call("POST", "monitoring/servers/"+uuid.NewString()+"/refresh", nil, 404)
	update := func(set string, args ...any) {
		t.Helper()
		if _, err := q.exec("update monitor_hosts set "+set+" where server_id=?", append(args, id)...); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		t.Helper()
		var n int
		if err := q.row("select count(*) from monitor_samples where server_id=?", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	update("enabled=0")
	call("POST", path, nil, 409)
	update("enabled=1,raw_json=null,failures=1,next_at=?", now()+60000)
	before := count()
	call("POST", path, nil, 201)
	if after := count(); after != before {
		t.Fatalf("manual refresh ignored backoff: %d -> %d", before, after)
	}
	update("failures=0,next_at=0")
	var jobs sync.WaitGroup
	for range 3 {
		jobs.Go(func() {
			host := data(call("POST", path, nil, 201))
			if host["serverId"] != id || host["status"] != "OK" || host["metrics"] == nil {
				t.Errorf("unexpected manual refresh %v", host)
			}
		})
	}
	jobs.Wait()
	if after := count(); after != before+1 {
		t.Fatalf("concurrent refreshes produced %d samples", after-before)
	}
	// With another process holding the lease, manual readers wait and never dispatch again.
	update("next_at=0,lease='another-worker',lease_until=?", now()+5000)
	done := make(chan error, 1)
	go func() {
		time.Sleep(350 * time.Millisecond)
		_, err := q.exec("update monitor_hosts set lease=null,lease_until=0 where server_id=? and lease='another-worker'", id)
		done <- err
	}()
	start := time.Now()
	call("POST", path, nil, 201)
	elapsed := time.Since(start)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if elapsed < 300*time.Millisecond || count() != before+1 {
		t.Fatal("refresh did not share existing lease")
	}
}
