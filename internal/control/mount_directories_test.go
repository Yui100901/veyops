package control

import (
	"strings"
	"testing"
)

func TestDirectoryScanBudgetAndIdentity(t *testing.T) {
	var gate mountGate
	var release func()
	for _, id := range []string{"a", "b", "c", "d"} {
		var ok bool
		release, ok = gate.acquire(id)
		if !ok {
			t.Fatal(id)
		}
	}
	if _, ok := gate.acquire("a"); ok {
		t.Fatal("duplicate host")
	}
	if _, ok := gate.acquire("e"); ok {
		t.Fatal("fifth scan")
	}
	release()
	if _, ok := gate.acquire("e"); !ok {
		t.Fatal("leaked capacity")
	}
	paths := make([]measuredPath, 2)
	s, n, e := measuredDirectories([]byte(`{"used":19,"rows":[{"key":1,"bytes":7,"ok":true}]}`), paths)
	if e != nil || n != 7 || paths[0].Bytes != nil || *paths[1].Bytes != 7 || len(s.Notes) == 0 {
		t.Fatal(n, e)
	}
	for _, data := range []string{`{"changed":true}`, `{"used":1,"rows":[{"key":2,"bytes":1}]}`, `{"used":1,"rows":[{"key":0},{"key":0}]}`} {
		if _, _, e := measuredDirectories([]byte(data), paths); e == nil {
			t.Fatal(data)
		}
	}
}

func TestMountLayerAccounting(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	paths := []measuredPath{{Path: "/data", Kind: "ARTIFACT", size: 11}}
	raw := encode(object{"used": 203, "rows": []object{{"key": 0, "size": 11, "single": true, "ok": true, "bytes": 16}, {"image": id, "bytes": 42, "ok": true}, {"image": "*", "bytes": 14, "ok": true}}, "images": []object{{"id": id, "tags": []string{"local:v1"}, "logical": 999}}})
	s, total, e := measuredDirectories([]byte(raw), paths)
	if e != nil || total != 72 || !paths[0].single {
		t.Fatal(total, e)
	}
	items, docker, e := mountLayerReport("host", paths, s, nil)
	if e != nil || len(items) != 3 || items[0]["kind"] != "IMAGE" || *docker["sharedBytes"].(*int64) != 14 {
		t.Fatal(items, docker, e)
	}
}
