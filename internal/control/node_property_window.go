package control

// Rules operate on sample time in milliseconds. A due time is a lower
// bound for the next observation, never permission to fire on a timer.
type propertyCondition struct {
	Field     string   `json:"field"`
	Mode      string   `json:"mode"`
	Threshold *float64 `json:"threshold,omitempty"`
	Recovery  *float64 `json:"recovery,omitempty"`
	Duration  int64    `json:"durationSeconds"`
	Reminder  int64    `json:"reminderSeconds"`
	Reentry   int64    `json:"reentrySeconds"`
}

func (c propertyCondition) valid(f nodeField) bool {
	if c.Field != f.Key || f.Type == "credential" || c.Duration < 0 || c.Duration > 604800 || c.Reminder < 0 || c.Reminder > 2592000 || c.Reentry < 0 || c.Reentry > 2592000 {
		return false
	}
	if c.Mode == "CHANGE" {
		return c.Threshold == nil && c.Recovery == nil && c.Reminder == 0
	}
	if (f.Type != "number" && f.Type != "integer") || c.Threshold == nil || c.Recovery == nil {
		return false
	}
	return c.Mode == "HIGH" && *c.Threshold > *c.Recovery || c.Mode == "LOW" && *c.Threshold < *c.Recovery
}

type propertyWindow struct {
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	Message      string `json:"messageId,omitempty"`
	Observed     int64  `json:"observedAt,omitempty"`
	Received     int64  `json:"receivedAt,omitempty"`
	Since        int64  `json:"since,omitempty"`
	Cycle        int64  `json:"cycle"`
	Active       bool   `json:"active"`
	LastEvent    string `json:"lastEvent,omitempty"`
	LastAt       int64  `json:"lastEventAt,omitempty"`
	LastReceived int64  `json:"lastReceivedAt,omitempty"`
	Next         int64  `json:"nextAt,omitempty"`
	Expires      int64  `json:"expiresAt,omitempty"`
	// Only compare hashes. Do not return them to clients.
	Base             string `json:"base,omitempty"`
	Candidate        string `json:"candidate,omitempty"`
	PendingOperation string `json:"pendingOperation,omitempty"`
}

func (w *propertyWindow) interrupt(reason string) {
	w.Since, w.Next, w.Expires = 0, 0, 0
	w.Base, w.Candidate, w.PendingOperation = "", "", ""
	w.Status, w.Reason = "UNKNOWN", reason
	// Preserve an open cycle. Loss of signal is never a recovery.
}

func (w *propertyWindow) expire(at int64) bool {
	if w.Expires == 0 || w.Expires > at {
		return false
	}
	w.interrupt("GAP")
	return true
}

// Only a validated operation from this uninterrupted candidate can
// cause its eventual transition. Periodic confirmations often omit it.
func (w *propertyWindow) transition(c propertyCondition, s propertySample, value any, live bool, period int64) (string, string) {
	before, candidate := w.Since, w.Candidate
	event := w.observe(c, s, value, live, period)
	op := s.Operation
	if op == "" && (w.Since == before && before != 0 || event == "property.changed" && w.Base == candidate) {
		op = w.PendingOperation
	}
	w.PendingOperation = ""
	if w.Status == "PENDING" {
		w.PendingOperation = op
	}
	return event, op
}

func (w *propertyWindow) observe(c propertyCondition, s propertySample, value any, live bool, period int64) string {
	if s.Observed <= w.Observed {
		return ""
	}
	gap := w.expire(s.Received) || w.Reason == "GAP"
	w.Message, w.Observed, w.Received = s.Message, s.Observed, s.Received
	switch {
	case s.Historical:
		w.interrupt("HISTORICAL")
	case s.Retained:
		w.interrupt("RETAINED")
	case s.Observed > s.Received:
		w.interrupt("CLOCK_SKEW")
	case s.Quality != "GOOD":
		w.interrupt(s.Quality)
	case !live || !recentEvent(s.Observed, s.Received) || reportFreshness(s.Observed, period, s.Received) != "FRESH":
		w.interrupt("STALE")
	default:
		w.Expires = s.Observed + period*2000 + 1
		w.Next = w.Expires
		if c.Mode == "CHANGE" {
			return w.changed(c, tokenHash(encode(value)))
		}
		n, ok := value.(float64)
		if !ok {
			w.interrupt("BAD")
			return ""
		}
		hit, recovered := n > *c.Threshold, n < *c.Recovery
		if c.Mode == "LOW" {
			hit, recovered = n < *c.Threshold, n > *c.Recovery
		}
		if w.Active && recovered {
			w.Active, w.Since = false, 0
			w.Status, w.Reason = "NORMAL", "RECOVERED"
			return w.emit("property.recovered")
		}
		if !hit {
			if w.Active {
				w.Status, w.Reason = "ACTIVE", "HYSTERESIS"
				w.Since = 0
			} else {
				w.Status, w.Reason = "NORMAL", "IN_RANGE"
				if w.Since != 0 {
					w.Reason = "INTERRUPTED"
				}
				w.Since = 0
			}
			return ""
		}
		if !w.sustained(c) {
			if gap {
				w.Reason = "GAP_RESTART"
			}
			return ""
		}
		if w.Active {
			w.Status, w.Reason = "ACTIVE", "ALREADY_ACTIVE"
			if c.Reminder == 0 || !w.elapsed(c.Reminder, "REMINDER_WAIT") {
				return ""
			}
			w.Reason = "REMINDER_DUE"
			w.Next = min(w.Expires, w.Observed+c.Reminder*1000)
			return w.emit("property.reminder")
		}
		if !w.elapsed(c.Reentry, "REENTRY") {
			return ""
		}
		w.Cycle++
		w.Status, w.Reason, w.Active = "ACTIVE", "SUSTAINED", true
		event := w.emit("property.triggered")
		if c.Reminder > 0 {
			w.Next = min(w.Expires, w.LastAt+c.Reminder*1000)
		}
		return event
	}
	return ""
}

func (w *propertyWindow) emit(event string) string {
	w.LastEvent, w.LastAt, w.LastReceived = event, w.Observed, w.Received
	return event
}

func (w *propertyWindow) sustained(c propertyCondition) bool {
	if w.Since == 0 {
		w.Since = w.Observed
	}
	w.Status, w.Reason = "PENDING", "DURATION"
	if due := w.Since + c.Duration*1000; due > w.Observed {
		w.Next = min(w.Expires, due)
		return false
	}
	return true
}

// Enforce both clocks. Catching up a delayed stream cannot send a burst of reminders.
func (w *propertyWindow) elapsed(seconds int64, reason string) bool {
	if w.LastAt == 0 || seconds == 0 {
		return true
	}
	left := seconds*1000 - min(w.Observed-w.LastAt, w.Received-w.LastReceived)
	if left <= 0 {
		return true
	}
	w.Reason = reason
	w.Next = min(w.Expires, w.Observed+left)
	return false
}

func (w *propertyWindow) changed(c propertyCondition, digest string) string {
	if w.Base == "" || w.Base == digest {
		w.Status, w.Reason = "NORMAL", "UNCHANGED"
		if w.Base == "" {
			w.Reason = "BASELINE"
		}
		w.Base, w.Candidate, w.Since = digest, "", 0
		return ""
	}
	if w.Candidate != digest {
		w.Since, w.Candidate = 0, digest
	}
	if !w.sustained(c) || !w.elapsed(c.Reentry, "REENTRY") {
		return ""
	}
	w.Status, w.Reason = "NORMAL", "CHANGED"
	w.Base, w.Candidate, w.Since = digest, "", 0
	w.Cycle++
	return w.emit("property.changed")
}
