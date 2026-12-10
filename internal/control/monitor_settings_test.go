package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestMountForecastBoundaries(t *testing.T) {
	id := "1"
	s := capacityState{capacityDisk: capacityDisk{MountID: &id, DeviceID: &id, At: 3600000, Used: 70, Free: 30}, Points: [][3]int64{{1200000, 30, 70}, {1800000, 40, 60}, {2400000, 50, 50}, {3000000, 60, 40}}}
	tests := []struct {
		name   string
		edit   func(*capacityState)
		reason string
	}{
		{"identity unknown", func(s *capacityState) { s.MountID = nil }, "INSUFFICIENT"},
		{"read only", func(s *capacityState) { s.ReadOnly = true }, "READ_ONLY"},
		{"remounted", func(s *capacityState) { s.Interrupted = true; s.Points = nil }, "DISCONTINUITY"},
		{"space reclaimed", func(s *capacityState) { s.Free = 60 }, "NOT_GROWING"},
		{"continuous growth", func(*capacityState) {}, "ESTIMATED"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			current := s
			tc.edit(&current)
			got := current.view(true)
			if got.Reason != tc.reason || (got.Exhaustion != nil) != (tc.reason == "ESTIMATED") {
				t.Fatal(got)
			}
		})
	}
}

func checkMonitorPolicies(t *testing.T, q *request, host string, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	path := "monitoring/servers/" + host
	write := func(query string, args ...any) {
		t.Helper()
		if _, err := q.exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	settings := data(call("GET", "monitoring/settings", nil, 200))
	call("PATCH", "monitoring/settings", object{"intervalSeconds": 2}, 400)
	call("PATCH", path, object{"enabled": "false"}, 400)
	call("PATCH", "monitoring/servers/"+uuid.NewString(), object{"enabled": false}, 404)
	call("PATCH", "monitoring/settings", object{"enabled": true, "intervalSeconds": 60, "retentionDays": 1}, 200)
	call("PATCH", path, object{"enabled": true, "interfaceName": "eth0"}, 200)
	write("update monitor_hosts set lease='old-sample',lease_until=?,raw_json='{}' where server_id=?", now()+30000, host)
	v := data(call("PATCH", path, object{"enabled": false, "interfaceName": nil}, 200))
	if v["status"] != "DISABLED" || v["interfaceName"] != nil {
		t.Fatal(v)
	}
	var lease string
	if err := q.row("select lease from monitor_hosts where server_id=? and raw_json is null and next_at=0", host).Scan(&lease); err != nil || lease != "cancelled:old-sample" {
		t.Fatal(lease, err)
	}
	call("PATCH", path, object{"enabled": true}, 200)
	at := now()
	write("update monitor_hosts set lease='another-sample',sampled_at=?,raw_json='{}',metrics_json='{}' where server_id=?", at, host)
	settingsPath := "monitoring/settings"
	call("PATCH", settingsPath, object{"intervalSeconds": 61}, 200)
	if err := q.row("select lease from monitor_hosts where server_id=? and raw_json is null and next_at>=?", host, at).Scan(&lease); err != nil || lease != "cancelled:another-sample" {
		t.Fatal(lease, err)
	}
	write("update monitor_hosts set raw_json='{}' where server_id=?", host)
	mount := object{"sampledAt": at, "mount": "/", "source": "/dev/root", "deviceId": "8:1", "mountId": "24", "readOnly": false, "usedBytes": 80, "availableBytes": 20, "totalBytes": 100, "usedPercent": 80, "low": true, "notified": true, "streak": 3, "futureField": "retained", "points": [][]int64{{at - 1800000, 50, 50}, {at - 1200000, 60, 40}, {at - 600000, 70, 30}, {at, 80, 20}}}
	write("insert into mount_capacity_hosts(server_id,state_json) values(?,?) on conflict(server_id) do update set state_json=excluded.state_json", host, encode([]object{mount}))
	v = data(call("GET", path+"/capacity", nil, 200))
	disk := obj(items(v["mounts"])[0])
	if disk["status"] != "LOW" || disk["forecastReason"] != "ESTIMATED" || disk["exhaustionAt"] != float64(at+1200000) {
		t.Fatal(disk)
	}
	call("PATCH", path+"/capacity", object{"usedPercent": 0, "consecutiveSamples": 3}, 400)
	call("PATCH", path+"/capacity", object{"usedPercent": 85, "consecutiveSamples": 4}, 200)
	var raw string
	if err := q.row("select state_json from mount_capacity_hosts where server_id=?", host).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var after []object
	if err := json.Unmarshal([]byte(raw), &after); err != nil || len(after) != 1 || after[0]["streak"] != float64(0) || after[0]["futureField"] != "retained" || after[0]["notified"] != true {
		t.Fatal(raw, err)
	}
	cutoff := at - 86400000
	first, last := uuid.NewString(), uuid.NewString()
	write("insert into monitor_samples(id,server_id,at,metrics_json) values(?,?,?,'{}'),(?,?,?,'{}')", first, host, cutoff-1, last, host, cutoff)
	write("update monitor_hosts set sampled_at=?,metrics_json='{}',raw_json='{}' where server_id=?", cutoff-1, host)
	for range 2 {
		if err := q.api.PruneMonitorSamples(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := q.row("select count(*) from monitor_samples where id in(?,?)", first, last).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err := q.row("select count(*) from monitor_samples where id=?", last).Scan(&n); err != nil || n != 1 {
		t.Fatal("boundary sample removed", n, err)
	}
	v = data(call("GET", path+"/capacity", nil, 200))
	disk = obj(items(v["mounts"])[0])
	if v["status"] != "WAITING" || disk["status"] != "UNKNOWN" || disk["forecastReason"] != "STALE" || disk["exhaustionAt"] != nil {
		t.Fatal(v)
	}
	call("PATCH", settingsPath, settings, 200)
}
