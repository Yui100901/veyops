package control

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type providerOrderFixture struct {
	*chatFixture
	t *testing.T
}

func (f providerOrderFixture) create(name string, enabled ...bool) string {
	f.t.Helper()
	body := object{"name": name, "model": name, "baseUrl": "https://example.invalid/v1", "apiKey": "private-provider-" + name}
	if len(enabled) > 0 {
		body["enabled"] = enabled[0]
	}
	return field(f.post(f.t, "providers", body, 201), "id")
}

func (f providerOrderFixture) call(method, path string, body object, status int) json.RawMessage {
	f.t.Helper()
	w := f.do(method, "providers"+path, body)
	if w.Code != status || strings.Contains(w.Body.String(), "private-provider-") {
		f.t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	var reply struct{ Data json.RawMessage }
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		f.t.Fatal(err)
	}
	return reply.Data
}

func (f providerOrderFixture) assertOrder(want ...string) []object {
	f.t.Helper()
	order, err := f.q.providerOrder()
	if err != nil || !slices.Equal(order, want) {
		f.t.Fatalf("order %v want %v err %v", order, want, err)
	}
	var primary string
	var active, total int
	if err = f.q.row(`select coalesce(max(id),''),count(*),(select count(*) from ai_providers) from ai_providers where enabled=1`).Scan(&primary, &active, &total); err != nil || active != min(1, len(want)) || active == 1 && primary != want[0] {
		f.t.Fatal("physical primary", primary, active, err)
	}
	var rows []object
	if err = json.Unmarshal(f.call("GET", "", nil, 200), &rows); err != nil || rows == nil || len(rows) != total {
		f.t.Fatal("list", rows, err)
	}
	for i, r := range rows {
		priority := 0
		if i < len(want) {
			priority = i + 1
			if r["id"] != want[i] {
				f.t.Fatalf("priority %d got %v want %s", priority, r["id"], want[i])
			}
		}
		if r["priority"] != float64(priority) || r["enabled"] != (priority > 0) {
			f.t.Fatal("selection", r)
		}
	}
	return rows
}

func TestAgentProviderOrder(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := providerOrderFixture{setupChat(t, driver, loc), t}
		f.assertOrder()
		a := f.create("primary")
		b := f.create("second")
		c := f.create("third", true)
		unset := field(f.post(t, "providers", object{"name": "unset", "baseUrl": "https://example.invalid", "model": "unset"}, 201), "id")
		f.assertOrder(a, c)
		f.call("PATCH", "/"+b, object{"enabled": true}, 200)
		f.call("PATCH", "/"+c, object{"name": "updated", "model": "edited", "enabled": true}, 200)
		before := []string{a, c, b}
		f.assertOrder(before...)
		for _, body := range []object{
			{}, {"providerIds": before}, {"expectedOrder": before},
			{"providerIds": nil, "expectedOrder": before}, {"providerIds": before, "expectedOrder": nil},
			{"providerIds": "all", "expectedOrder": before}, {"providerIds": before, "expectedOrder": []string{b, b}},
			{"providerIds": []string{" "}, "expectedOrder": before}, {"providerIds": []any{a, nil}, "expectedOrder": before},
			{"providerIds": []string{a, a}, "expectedOrder": before}, {"providerIds": []string{uuid.NewString()}, "expectedOrder": before},
			{"providerIds": []string{unset}, "expectedOrder": before}, {"providerIds": before, "expectedOrder": before, "invalid": true},
		} {
			f.call("PUT", "/order", body, 400)
		}
		f.call("PUT", "/order", object{"providerIds": []string{}, "expectedOrder": []string{a, b, c}}, 409)
		f.assertOrder(before...)
		after := []string{c, b, a}
		save := object{"providerIds": after, "expectedOrder": before}
		block, unblock := `create trigger fail_order before insert on audit_logs when new.action='ai.provider.order' begin select raise(abort,'fixture'); end`, "drop trigger fail_order"
		if driver == "postgres" {
			block, unblock = "alter table audit_logs add constraint fail_order check(action<>'ai.provider.order')", "alter table audit_logs drop constraint fail_order"
		}
		f.put(t, block)
		f.call("PUT", "/order", save, 500)
		f.assertOrder(before...)
		f.put(t, unblock)
		data := f.call("PUT", "/order", save, 200)
		rows := f.assertOrder(after...)
		if string(data) != encode(rows) {
			t.Fatalf("order response does not match provider list: %s", data)
		}
		var details string
		if err := f.q.row("select details_json from audit_logs where action='ai.provider.order'").Scan(&details); err != nil || !strings.Contains(details, encode(after)) || strings.Contains(details, "private-provider-") {
			t.Fatal("audit", details, err)
		}

		// An unavailable provider stays visible at its configured priority.
		// It can be removed without first repairing or replacing the key.
		credential := rows[0]["credentialId"]
		f.put(t, "update credentials set status='DISABLED' where id=?", credential)
		if got := f.assertOrder(after...); got[0]["configured"] != false {
			t.Fatal("disabled credential marked usable")
		}
		f.call("PUT", "/order", object{"providerIds": []string{b, a}, "expectedOrder": after}, 200)
		f.assertOrder(b, a)
		f.call("PUT", "/order", object{"providerIds": after, "expectedOrder": []string{b, a}}, 400)
		f.call("PATCH", "/"+c, object{"enabled": true}, 400)
		f.call("PATCH", "/"+c, object{"enabled": true, "apiKey": "private-provider-replacement"}, 200)
		f.assertOrder(b, a, c)
		f.call("PATCH", "/"+b, object{"enabled": false}, 200)
		f.assertOrder(a, c)
		f.call("DELETE", "/"+a, nil, 200)
		f.assertOrder(c)
		f.call("PUT", "/order", object{"providerIds": []string{}, "expectedOrder": []string{c}}, 200)
		f.create("later")
		f.assertOrder()
		f.call("PUT", "/order", object{"providerIds": []string{b, c}, "expectedOrder": []string{}}, 200)
		f.call("DELETE", "/"+c, nil, 200)
		f.assertOrder(b)
	})
}

func TestAgentProviderOrderConcurrency(t *testing.T) {
	controlDatabases(t, func(t *testing.T, driver, loc string) {
		f := providerOrderFixture{setupChat(t, driver, loc), t}
		a, b, c := f.create("one", true), f.create("two", true), f.create("three", true)
		start := make(chan struct{})
		type result struct {
			code  int
			order []string
		}
		done := make(chan result, 2)
		for _, next := range [][]string{{b, a, c}, {c, b, a}} {
			go func() {
				<-start
				w := f.do("PUT", "providers/order", object{"providerIds": next, "expectedOrder": []string{a, b, c}})
				done <- result{w.Code, next}
			}()
		}
		close(start)
		first, second := <-done, <-done
		if first.code == 409 {
			first, second = second, first
		}
		if first.code != 200 || second.code != 409 {
			t.Fatal("lost update", first.code, second.code)
		}
		f.assertOrder(first.order...)
		// A legacy writer can change the single primary without knowing about
		// fallback settings. Its selection must not adopt the previous list.
		f.put(t, "update ai_providers set enabled=0 where enabled=1")
		f.assertOrder()
		f.put(t, "update ai_providers set enabled=1 where id=?", a)
		f.assertOrder(a)
		f.put(t, "update system_settings set value_json=? where key=?", encode(providerFallbacks{a, []string{a, b, b, uuid.NewString(), c}}), providerOrderKey)
		f.assertOrder(a, b, c)
		f.put(t, "update system_settings set value_json='invalid' where key=?", providerOrderKey)
		f.assertOrder(a)
	})
}
