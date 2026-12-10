package contract

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestAgentV1Fixture(t *testing.T) {
	raw, e := os.ReadFile("../../api/openapi/agent-v1.fixture.json")
	if e != nil {
		t.Fatal(e)
	}
	var frames struct {
		Invoke AgentInvoke
		Cancel AgentCancel
		Event  AgentEvent
	}
	if e = json.Unmarshal(raw, &frames); e != nil {
		t.Fatal(e)
	}
	if frames.Invoke.Identity.Role != OPERATOR || frames.Invoke.Version != V1 || frames.Invoke.Type != Invoke || frames.Invoke.Tool != "portal.list" || frames.Event.Sequence != 1 || frames.Event.Event != Cancelled || frames.Cancel.RequestId != frames.Invoke.RequestId || frames.Event.RequestId != frames.Invoke.RequestId {
		t.Fatal(frames)
	}
	var expected map[string]any
	if e = json.Unmarshal(raw, &expected); e != nil {
		t.Fatal(e)
	}
	for key, frame := range map[string]any{"invoke": frames.Invoke, "cancel": frames.Cancel, "event": frames.Event} {
		bytes, e := json.Marshal(frame)
		if e != nil {
			t.Fatal(e)
		}
		var value any
		_ = json.Unmarshal(bytes, &value)
		if !reflect.DeepEqual(value, expected[key]) {
			t.Fatal(key)
		}
	}
}
