package control

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
)

// Only public disk fields are embedded in the response. Counters, boot identity,
// and notification delivery flags stay in the persisted sampler state.
type capacityDisk struct {
	Mount    string  `json:"mount"`
	Source   string  `json:"source"`
	MountKey string  `json:"mountKey,omitempty"`
	MountID  *string `json:"mountId"`
	DeviceID *string `json:"deviceId"`
	ReadOnly bool    `json:"readOnly"`
	Total    int64   `json:"totalBytes"`
	Used     int64   `json:"usedBytes"`
	Free     int64   `json:"availableBytes"`
	Percent  int     `json:"usedPercent"`
	At       int64   `json:"sampledAt"`
}
type capacityState struct {
	capacityDisk
	Low         bool
	Interrupted bool
	Points      [][3]int64
}
type capacityEstimate struct {
	Growth     *int64 `json:"growthBytes"`
	Since      *int64 `json:"growthSince"`
	Exhaustion *int64 `json:"exhaustionAt"`
	Reason     string `json:"forecastReason"`
}
type capacityView struct {
	capacityDisk
	capacityEstimate
	Status string `json:"status"`
}

func (s capacityState) view(fresh bool) capacityView {
	identified := s.MountID != nil && *s.MountID != "" && s.DeviceID != nil && *s.DeviceID != ""
	v := capacityView{capacityDisk: s.capacityDisk, Status: "UNKNOWN"}
	switch {
	case !fresh:
		v.Reason = "STALE"
		return v
	case !identified:
		v.Reason = "INSUFFICIENT"
		return v
	case s.ReadOnly:
		v.Status, v.Reason = "READ_ONLY", "READ_ONLY"
		return v
	case s.Low:
		v.Status = "LOW"
	default:
		v.Status = "OK"
	}
	v.Reason = "INSUFFICIENT"
	if s.Interrupted {
		v.Reason = "DISCONTINUITY"
	}
	if len(s.Points) == 0 || s.Points[0][0] >= s.At {
		return v
	}
	first := s.Points[0]
	span := s.At - first[0]
	change := s.Used - first[1]
	v.Growth, v.Since = &change, &first[0]
	points := s.Points
	if points[len(points)-1][0] != s.At {
		points = append(points, [3]int64{s.At, s.Used, s.Free})
	}
	if span < 30*60000 || len(points) < 4 {
		return v
	}
	v.Reason = "NOT_GROWING"
	increases := 0
	for i := 1; i < len(points); i++ {
		before, after := points[i-1], points[i]
		if after[1] < before[1] || after[2] > before[2] {
			return v
		}
		if after[1] > before[1] && after[2] < before[2] {
			increases++
		}
	}
	recent := points[len(points)-3]
	if increases < 3 || s.Free >= recent[2] || s.Used <= recent[1] {
		return v
	}
	estimate := math.Round(float64(s.At) + float64(s.Free)*float64(span)/float64(first[2]-s.Free))
	if estimate > 8.64e15 || math.IsNaN(estimate) || math.IsInf(estimate, 0) {
		v.Reason = "INSUFFICIENT"
		return v
	}
	at := int64(estimate)
	v.Exhaustion = &at
	v.Reason = "ESTIMATED"
	return v
}

func (q *request) mountCapacity(write bool) (any, error) {
	id, err := resourceParam(q, "id")
	if err != nil {
		return nil, err
	}
	if write {
		if err = q.lockMonitorSettings(); err != nil {
			return nil, err
		}
	}
	host, err := q.monitoredHost(id)
	if err != nil {
		return nil, err
	}
	used, streak, raw := 90, 3, "[]"
	err = q.row("select used_percent,consecutive_samples,state_json from mount_capacity_hosts where server_id=?", id).Scan(&used, &streak, &raw)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return nil, err
	}
	if write {
		input, err := q.body("usedPercent", "consecutiveSamples")
		if err != nil {
			return nil, err
		}
		if !inRange(input["usedPercent"], 1, 100, true) || !inRange(input["consecutiveSamples"], 1, 20, true) {
			return nil, reject(400, "磁盘使用率阈值或连续采样次数无效")
		}
		pct, samples := int(input["usedPercent"].(float64)), int(input["consecutiveSamples"].(float64))
		if pct != used || samples != streak || missing {
			// Preserve fields from previous and newer samplers, including notification state.
			var states []map[string]json.RawMessage
			if err = json.Unmarshal([]byte(raw), &states); err != nil {
				return nil, err
			}
			for _, state := range states {
				if state == nil {
					return nil, errors.New("invalid persisted mount state")
				}
				state["streak"] = json.RawMessage("0")
			}
			raw = encode(states)
			_, err = q.exec("insert into mount_capacity_hosts(server_id,used_percent,consecutive_samples,state_json) values(?,?,?,?) on conflict(server_id) do update set used_percent=excluded.used_percent,consecutive_samples=excluded.consecutive_samples,state_json=excluded.state_json", id, pct, samples, raw)
			if err != nil {
				return nil, err
			}
		}
		used, streak = pct, samples
		if err = q.audit("monitoring.capacity.update", "server", id, input); err != nil {
			return nil, err
		}
	}
	var states []capacityState
	if err = json.Unmarshal([]byte(raw), &states); err != nil {
		return nil, err
	}
	status := field(host, "status")
	if status == "OK" && len(states) == 0 {
		status = "WAITING"
	}
	at := host["sampledAt"]
	if len(states) > 0 {
		at = states[0].At
	}
	views := make([]capacityView, 0, len(states))
	for _, s := range states {
		views = append(views, s.view(status == "OK" && host["sampledAt"] == s.At))
	}
	return object{"serverId": id, "status": status, "sampledAt": at, "policy": object{"usedPercent": used, "consecutiveSamples": streak}, "mounts": views}, nil
}
