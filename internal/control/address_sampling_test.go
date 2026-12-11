package control

import (
	"github.com/Yui100901/veyops/internal/addressprobe"
	"github.com/google/uuid"
	"testing"
)

func checkAddressSampling(t *testing.T, q *request, service string) {
	t.Helper()
	id := uuid.NewString()
	at := now()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := q.exec(sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("insert into service_addresses(id,service_id,name,url,position) values(?,?,'periodic','http://localhost/',19)", id, service)
	exec("insert into address_probes(address_id,revision,enabled,interval_seconds,failure_threshold,certificate_days,next_at,lease_until) values(?,1,1,30,1,7,0,0)", id)
	claim := func(stamp int64) addressClaim {
		t.Helper()
		cs, e := q.claimAddressSamples(stamp)
		if e != nil {
			t.Fatal(e)
		}
		for _, c := range cs {
			if c.id == id {
				return c
			}
		}
		t.Fatal("missing due address", cs)
		return addressClaim{}
	}
	old := claim(at)
	if other, e := q.claimAddressSamples(at); e != nil || len(other) != 0 {
		t.Fatal("duplicate claim", other, e)
	}
	exec("update address_probes set revision=2,lease=null,lease_until=0 where address_id=?", id)
	down := addressprobe.Result{Status: "DOWN", Category: "NETWORK"}
	if e := q.finishProbe(old, down, at+1); e != nil {
		t.Fatal(e)
	}
	c := claim(at + 2)
	if e := q.finishProbe(c, down, at+3); e != nil {
		t.Fatal(e)
	}
	if e := q.finishProbe(c, down, at+4); e != nil {
		t.Fatal(e)
	}
	exec("update address_probes set next_at=0 where address_id=?", id)
	c = claim(at + 5)
	code := 200
	if e := q.finishProbe(c, addressprobe.Result{Status: "UP", Category: "OK", HTTP: &code}, at+6); e != nil {
		t.Fatal(e)
	}
	var samples, events int
	if e := q.row("select count(*) from address_probe_samples where address_id=?", id).Scan(&samples); e != nil || samples != 2 {
		t.Fatal(samples, e)
	}
	if e := q.row("select count(distinct kind) from address_probe_alert_events where address_id=? and kind in ('RECOVERY','FAILURE')", id).Scan(&events); e != nil || events != 2 {
		t.Fatal(events, e)
	}
}
