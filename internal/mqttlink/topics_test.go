package mqttlink

import "testing"

func TestTopicIsolation(t *testing.T) {
	c := Config{Prefix: "hvac/one", Topics: map[string]string{"REPORT": "temperature"}}
	if c.Normalize() != nil {
		t.Fatal(c)
	}
	for k := range c.Topics {
		if id, kind := c.Decode(c.Topic("west-1", k)); id != "west-1" || kind != k {
			t.Fatal(id, kind)
		}
	}
	for _, s := range []string{"hvac/one/+/temperature", "hvac/one/west/report", "hvac/one/west/one/temperature", "hvac/one//temperature", "hvac/other/west/temperature"} {
		if id, k := c.Decode(s); id != "" || k != "" {
			t.Fatal(s)
		}
	}
	for _, bad := range []Config{{Prefix: "a/#"}, {Prefix: "a/+"}, {Prefix: "$share/x"}, {Topics: map[string]string{"NO": "wrong"}}, {Topics: map[string]string{"COMMAND": "receipt"}}, {Topics: map[string]string{"COMMAND": "cmd/+"}}} {
		if bad.Normalize() == nil {
			t.Fatal("accepted ambiguous topic")
		}
	}
}
