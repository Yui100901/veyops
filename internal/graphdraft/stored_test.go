package graphdraft

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

func TestPresentHistoricalCanvas(t *testing.T) {
	flow := func(id string) Object {
		return Object{"id": id, "name": id, "nodes": []any{Object{"id": "start", "type": "START"}, Object{"id": "build", "type": "BUILD"}, Object{"id": "end", "type": "END", "approval": Object{"buildNodeId": "build"}}}, "edges": []any{Object{"from": "start", "to": "build"}}, "outputBindings": Object{"out": Object{"kind": "FIRST_AVAILABLE", "sources": []any{Object{"kind": "AS_GIT_REF", "source": Object{"kind": "OUTPUT", "nodeId": "build"}}}}}, "edgeSelections": Object{"start": []any{"build"}}}
	}
	second := flow("second")
	config := Object{"deployment": Object{"writeNodeId": "build", "verificationNodeId": "end"}, "artifacts": []any{Object{"consumerNodeId": "build"}}}
	list(second, "nodes")[0].(Object)["start"] = config
	def := Object{"flows": []any{flow("first"), second}}
	if PresentStored(def) {
		t.Fatal("unexpected review flag")
	}
	canvas := def["canvas"].(Object)
	key := sha256.Sum256([]byte(`["second","build"]`))
	build := fmt.Sprintf("canvas-%x-1", key[:12])
	nodes := list(canvas, "nodes")
	ep := list(canvas, "endpoints")[1].(Object)
	src := list(ep["outputBindings"].(Object)["out"].(Object), "sources")[0].(Object)["source"].(Object)
	mapped := nodes[3].(Object)["start"].(Object)
	if mapped["deployment"].(Object)["writeNodeId"] != build || mapped["deployment"].(Object)["verificationNodeId"] != nodes[5].(Object)["id"] || list(mapped, "artifacts")[0].(Object)["consumerNodeId"] != build || config["deployment"].(Object)["writeNodeId"] != "build" {
		t.Fatal(mapped, config)
	}
	if src["nodeId"] != build || list(ep["edgeSelections"].(Object), "second")[0] != build || nodes[5].(Object)["approval"].(Object)["buildNodeId"] != build || list(canvas, "edges")[1].(Object)["from"] != "second" {
		t.Fatal(canvas)
	}
	if list(second, "nodes")[1].(Object)["id"] != "build" || list(second, "nodes")[1].(Object)["referenceName"] != nil {
		t.Fatal("historical flow was altered")
	}
}
func TestPresentStoredEntryMigration(t *testing.T) {
	n := Object{"id": "entry", "type": "START", "start": Object{"release": Object{"targets": Object{"serverIds": []any{"host"}}}, "sources": []any{Object{"id": "source", "allowRefOverride": false}}}}
	finish := Object{"id": "end", "type": "END", "finish": Object{"retention": "old"}, "referenceName": "START-entry"}
	def := Object{"canvas": Object{"model": "FLOW_V2", "nodes": []any{n, finish}, "templates": []any{}}}
	if !PresentStored(def) || n["referenceName"] != "start-entry-2" || n["start"].(Object)["execution"].(Object)["serverId"] != "host" {
		t.Fatal(def)
	}
	if PresentStored(def) {
		t.Fatal("normalized draft still requires review")
	}
}
