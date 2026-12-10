package schedule

import (
	"testing"
	"time"
)

func stamp(t *testing.T, s string) int64 {
	t.Helper()
	v, e := time.Parse(time.RFC3339, s)
	if e != nil {
		t.Fatal(e)
	}
	return v.UnixMilli()
}
func TestTimeSlots(t *testing.T) {
	for _, tc := range []struct{ expr, zone, after, want string }{
		{"30 2 * * *", "America/New_York", "2026-03-08T04:59:00Z", "2026-03-09T06:30:00Z"},
		{"30 1 * * *", "America/New_York", "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
		{"30 1 * * *", "America/New_York", "2026-11-01T05:00:00Z", "2026-11-01T05:30:00Z"},
		{"0 0 * * 7", "Asia/Shanghai", "2026-12-11T16:00:00Z", "2026-12-12T16:00:00Z"},
		{"0 0 13 * MON", "UTC", "2026-12-12T12:00:00Z", "2026-12-13T00:00:00Z"},
	} {
		c, e := Parse(tc.expr, tc.zone)
		if e != nil {
			t.Fatal(e)
		}
		next, e := c.Next(stamp(t, tc.after))
		if e != nil || next != stamp(t, tc.want) {
			t.Errorf("%s: %v %v", tc, next, e)
		}
	}
	if _, e := Parse("0 3 1 * FRI#3", "UTC"); e == nil {
		t.Fatal("accepted unsupported expression")
	}
	s := Timing{Type: "INTERVAL", IntervalSeconds: 60}
	if v, e := s.Next(1200, 122000); v != 181200 || e != nil {
		t.Fatal(v, e)
	}
	if v, e := (Timing{Type: "ONCE", RunAt: 1000}).Next(0, 1000); v != 0 || e != nil {
		t.Fatal(v, e)
	}
}
