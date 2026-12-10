package control

import (
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"testing"
)

func TestRuntimeDiscoveryUnitInventory(t *testing.T) {
	rows, ok := listedUnits("live.service loaded active running live\nVEYOPS_UNIT_FILES\nlive.service enabled enabled\nstopped.service disabled enabled\nold.service alias -\nfoo@.service enabled -")
	if !ok || len(rows) != 2 || rows[1].Name != "stopped.service" {
		t.Fatal(rows, ok)
	}
	if _, ok = listedUnits("no marker"); ok {
		t.Fatal("incomplete inventory")
	}
}
func checkDiscoveredBindings(t *testing.T, q *request, host, project, service string) {
	t.Helper()
	tx, e := q.api.Database.BeginTx(q.Context(), nil)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	copy := *q
	copy.tx = tx
	q = &copy
	const runtime = "test.example"
	inventory := []dockerinventory.Instance{{Type: "DOCKER", Name: "replica-a", Runtime: "other", Project: "stack", Service: "api"}, {Type: "DOCKER", Name: "replica-b", Project: "stack", Service: "web"}, {Type: "DOCKER", Name: "replica-c", Project: "stack", Service: "web"}, {Type: "SYSTEMD", Name: runtime + ".service"}}
	for twice := 0; twice < 2; twice++ {
		matched, e := q.bindDiscovered(project, service, "test", runtime, host, map[string]bool{"stack": true}, inventory)
		if e != nil || !matched {
			t.Fatal(matched, e)
		}
		var n int
		e = q.row("select count(*) from service_log_sources where service_id=? and server_id=? and selector_json in (?,?) and enabled=0 and monitor_enabled=1", service, host, encode(selector{Kind: "COMPOSE_SERVICE", Project: "stack", Service: "web"}), encode(selector{Kind: "RUNTIME_NAME"})).Scan(&n)
		if e != nil || n != 2 {
			t.Fatal(n, e)
		}
	}
	if _, e = q.exec("update service_log_sources set removed_at=1 where service_id=? and server_id=? and selector_json=?", service, host, encode(selector{Kind: "COMPOSE_SERVICE", Project: "stack", Service: "web"})); e != nil {
		t.Fatal(e)
	}
	if _, e = q.bindDiscovered(project, service, "test", runtime, host, map[string]bool{"stack": true}, inventory); e != nil {
		t.Fatal(e)
	}
	var n int
	e = q.row("select count(*) from service_log_sources where service_id=? and server_id=? and removed_at=1", service, host).Scan(&n)
	if e != nil || n != 1 {
		t.Fatal(n, e)
	}
}
