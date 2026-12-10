// Package schedule computes the persisted UTC slots used by operations and external jobs.
package schedule

import (
	"errors"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

type Timing struct {
	Type            string `json:"type"`
	TimeZone        string `json:"timeZone"`
	Cron            string `json:"cron"`
	RunAt           int64  `json:"runAt"`
	IntervalSeconds int64  `json:"intervalSeconds"`
}

type field struct {
	mask uint64
	full bool
}

func (f field) has(n int) bool { return f.mask&(1<<n) != 0 }

func parseField(s string, lo, hi int, names []string, sunday bool) (field, error) {
	var f field
	invalid := errors.New("Cron 字段无效")
	value := func(s string) (int, error) {
		for i, name := range names {
			if s == name {
				return i + lo, nil
			}
		}
		if s == "" || strings.Trim(s, "0123456789") != "" {
			return 0, invalid
		}
		n, e := strconv.Atoi(s)
		if e != nil || n < lo || n > hi {
			return 0, invalid
		}
		return n, nil
	}
	for _, term := range strings.Split(s, ",") {
		r, stepText, stepped := strings.Cut(term, "/")
		step := 1
		if stepped {
			n, e := strconv.Atoi(stepText)
			if e != nil || strings.Trim(stepText, "0123456789") != "" || n < 1 {
				return f, invalid
			}
			step = min(n, hi+1)
		}
		a, b := lo, hi
		if r != "*" {
			first, last, ranged := strings.Cut(r, "-")
			var e error
			a, e = value(first)
			if e != nil {
				return f, e
			}
			if ranged {
				b, e = value(last)
				if e != nil || b < a {
					return f, invalid
				}
			} else if !stepped {
				b = a
			}
		}
		for n := a; n <= b; n += step {
			bit := n
			if sunday && bit == 7 {
				bit = 0
			}
			f.mask |= 1 << bit
		}
	}
	// cron-parser treats a field containing every possible day as a wildcard.
	maxValue := hi
	if sunday {
		maxValue = 6
	}
	f.full = true
	for n := lo; n <= maxValue; n++ {
		if !f.has(n) {
			f.full = false
			break
		}
	}
	return f, nil
}

type Calendar struct {
	loc    *time.Location
	fields [5]field
}

func Parse(expr, zone string) (*Calendar, error) {
	if zone == "" || zone == "Local" || len(zone) > 80 || len(expr) > 128 {
		return nil, errors.New("Cron 或时区无效")
	}
	loc, e := time.LoadLocation(zone)
	if e != nil {
		return nil, errors.New("请填写有效的 IANA 时区")
	}
	words := strings.Fields(strings.ToUpper(expr))
	if len(words) != 5 {
		return nil, errors.New("请输入五字段 Cron")
	}
	c := &Calendar{loc: loc}
	for i, r := range [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}} {
		var names []string
		if i == 3 {
			names = strings.Fields("JAN FEB MAR APR MAY JUN JUL AUG SEP OCT NOV DEC")
		}
		if i == 4 {
			names = strings.Fields("SUN MON TUE WED THU FRI SAT")
		}
		c.fields[i], e = parseField(words[i], r[0], r[1], names, i == 4)
		if e != nil {
			return nil, e
		}
	}
	return c, nil
}

func (c *Calendar) Next(after int64) (int64, error) {
	t := time.UnixMilli(after).UTC().Truncate(time.Minute).Add(time.Minute)
	end := t.AddDate(8, 0, 1)
	for t.Before(end) {
		local := t.In(c.loc)
		f := c.fields
		d, w := f[2].has(local.Day()), f[4].has(int(local.Weekday()))
		day := d || w
		if f[2].full || f[4].full {
			day = d && w
		}
		if !f[3].has(int(local.Month())) || !day || !f[1].has(local.Hour()) {
			// A zone transition may change the wall clock during this hour.
			next := t.Add(time.Duration(60-local.Minute()) * time.Minute)
			_, boundary := local.ZoneBounds()
			if !boundary.IsZero() && boundary.After(t) && boundary.Before(next) {
				next = boundary
			}
			t = next
			continue
		}
		if f[0].has(local.Minute()) {
			_, prev := t.Add(-24 * time.Hour).In(c.loc).Zone()
			_, off := local.Zone()
			if prev <= off {
				return t.UnixMilli(), nil
			}
			earlier := t.Add(-time.Duration(prev-off) * time.Second).In(c.loc)
			if earlier.Day() != local.Day() || earlier.Hour() != local.Hour() || earlier.Minute() != local.Minute() {
				return t.UnixMilli(), nil
			}
		}
		t = t.Add(time.Minute)
	}
	return 0, errors.New("Cron 表达式没有可计算的未来执行时间")
}

func (s Timing) Next(anchor, after int64) (int64, error) {
	switch s.Type {
	case "ONCE":
		if s.RunAt <= 0 || s.RunAt > 8640000000000000 {
			return 0, errors.New("无效的单次执行时间")
		}
		if s.RunAt <= after {
			return 0, nil
		}
		return s.RunAt, nil
	case "INTERVAL":
		if s.IntervalSeconds < 1 || s.IntervalSeconds > 31536000 {
			return 0, errors.New("执行间隔超出范围")
		}
		step := s.IntervalSeconds * 1000
		return anchor + max(int64(1), (after-anchor)/step+1)*step, nil
	case "CRON":
		c, e := Parse(s.Cron, s.TimeZone)
		if e != nil {
			return 0, e
		}
		return c.Next(after)
	default:
		return 0, errors.New("未知的周期类型")
	}
}
