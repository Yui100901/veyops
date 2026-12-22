package graphdraft

import "testing"

func TestEntrySafetyFields(t *testing.T) {
	c := dtoExample()
	start := list(c, "nodes")[0].(Object)["start"].(Object)
	work := list(c, "nodes")[1].(Object)
	work["operation"] = "CHECK"
	retry := Object{"safeToRepeat": true, "count": 2, "backoffSeconds": 10, "exitCodes": []any{42, 75}}
	work["shell"] = Object{"command": "check", "retry": retry}
	schedule := Object{"mode": "FIFO", "timeoutSeconds": 60}
	start["scheduling"] = schedule
	d := Object{"canvas": c}
	if _, err := DraftFields(d); err != nil {
		t.Fatal(err)
	}
	for k, v := range (Object{"safeToRepeat": false, "count": 4, "backoffSeconds": 0, "exitCodes": []any{75, 75}, "unknown": "bad"}) {
		prev, ok := retry[k]
		retry[k] = v
		if _, err := DraftFields(d); err == nil {
			t.Fatal(k)
		}
		if ok {
			retry[k] = prev
		} else {
			delete(retry, k)
		}
	}
	report := Object{"format": "JUNIT", "path": "test.xml", "required": true}
	work["shell"].(Object)["reports"] = []any{report}
	if _, err := DraftFields(d); err != nil {
		t.Fatal(err)
	}
	for k, v := range (Object{"format": "OTHER", "path": "", "required": "false", "command": "ignore"}) {
		prev, found := report[k]
		report[k] = v
		if _, err := DraftFields(d); err == nil {
			t.Fatal(k)
		}
		if found {
			report[k] = prev
		} else {
			delete(report, k)
		}
	}
	schedule["timeoutSeconds"] = 604801
	if _, err := DraftFields(d); err == nil {
		t.Fatal("limit")
	}
}
