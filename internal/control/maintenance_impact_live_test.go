package control

import (
	"encoding/json"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

const liveImpactUnit = "veyops-impact-fixture.service"
const liveImpactProps = "--property=LoadState,ActiveState,SubState,NRestarts,InvocationID,ExecMainStartTimestamp,ExecMainStartTimestampMonotonic,ExecMainStatus"

// The pinned SSH endpoint delegates only this fixed read to the runner's real
// systemd. Other commands keep their existing independent fixtures.
func serveImpactUnit(req *ssh.Request, ch ssh.Channel, deny *atomic.Bool) bool {
	if os.Getenv("VEYOPS_TEST_LIVE_IMPACT_UNIT") != "1" || req.Type != "exec" {
		return false
	}
	var cmd struct{ Command string }
	if ssh.Unmarshal(req.Payload, &cmd) != nil || cmd.Command != "LC_ALL=C systemctl show "+liveImpactProps+" -- '"+liveImpactUnit+"'" {
		return false
	}
	req.Reply(true, nil)
	var code uint32 = 1
	if !deny.Load() {
		out, err := exec.Command("systemctl", "show", liveImpactProps, "--", liveImpactUnit).Output()
		ch.Write(out)
		if err == nil {
			code = 0
		}
	}
	ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
	ch.Close()
	return true
}
func checkLiveServiceImpact(t *testing.T, q *request, host string, deny *atomic.Bool, call func(string, string, object, int) *httptest.ResponseRecorder, data func(*httptest.ResponseRecorder) object) {
	t.Helper()
	if os.Getenv("VEYOPS_TEST_LIVE_IMPACT_UNIT") != "1" {
		return
	}
	sudo := func(args ...string) {
		t.Helper()
		if b, e := exec.Command("sudo", append([]string{"-n"}, args...)...).CombinedOutput(); e != nil {
			t.Fatalf("systemd fixture %v: %s (%v)", args, b, e)
		}
	}
	sudo("systemd-run", "--quiet", "--unit="+liveImpactUnit, "/bin/sleep", "300")
	defer exec.Command("sudo", "-n", "systemctl", "stop", liveImpactUnit).Run()
	monitor, loc := uuid.NewString(), uuid.NewString()
	if _, e := q.exec("insert into service_monitors(id,name,revision) values(?,'live impact fixture',1)", monitor); e != nil {
		t.Fatal(e)
	}
	if _, e := q.exec("insert into service_log_sources(id,monitor_id,server_id,type,selector_json,enabled,monitor_enabled,alerts_enabled,read_from,next_at,lease_until) values(?,?,?,'SYSTEMD',?,0,1,0,0,0,0)", loc, monitor, host, encode(selector{Kind: "SYSTEMD_UNIT", Unit: liveImpactUnit})); e != nil {
		t.Fatal(e)
	}
	defer func() {
		if _, err := q.exec("delete from service_monitors where id=?", monitor); err != nil {
			t.Error(err)
		}
	}()
	refresh := func() { call("POST", "service-monitors/"+monitor+"/refresh?locationId="+loc, nil, 201) }
	preview := func() object {
		at := time.Now().UnixMilli()
		result := data(call("POST", "maintenance-windows/impact", object{"serverIds": []string{host}, "startsAt": at, "endsAt": at + 60000}, 201))
		for _, s := range items(result["services"]) {
			service := obj(s)
			if service["name"] == "live impact fixture" {
				return obj(items(service["positions"])[0])
			}
		}
		t.Fatal("missing service", result)
		return nil
	}
	refresh()
	old := preview()
	if old["health"] != "健康" {
		t.Fatal(old)
	}
	// Restart preserves the unit name while systemd replaces its invocation.
	token := func() string {
		var raw string
		if err := q.row("select instances_json from service_monitor_observations where location_id=?", loc).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var instances []struct {
			RunToken string `json:"runToken"`
		}
		if err := json.Unmarshal([]byte(raw), &instances); err != nil || len(instances) != 1 || instances[0].RunToken == "" {
			t.Fatalf("missing invocation identity: %s (%v)", raw, err)
		}
		return instances[0].RunToken
	}
	prior := token()
	sudo("systemctl", "restart", liveImpactUnit)
	refresh()
	if token() == prior || preview()["health"] != "健康" {
		t.Fatal("replacement invocation was not observed")
	}
	var changes int
	if err := q.row("select count(*) from service_monitor_events where location_id=? and kind='RESTARTED'", loc).Scan(&changes); err != nil || changes != 1 {
		t.Fatal(changes, err)
	}
	sudo("systemctl", "stop", liveImpactUnit)
	refresh()
	if p := preview(); p["health"] != "异常" {
		t.Fatal(p)
	}
	deny.Store(true)
	defer deny.Store(false)
	refresh()
	if p := preview(); p["health"] != "未知" || p["unavailableReason"] != "无法读取运行状态" {
		t.Fatal(p)
	}
	// Impact reports carry no confirmation revision and cannot authorize a write.
	call("POST", "maintenance-windows", old, 400)
}
