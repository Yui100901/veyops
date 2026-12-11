package control

import "slices"

type queueSampleTiming struct {
	Due, Lease, Sampled *int64
}

type queueSampleStats struct {
	Sources             int    `json:"sources"`
	DueCount            int    `json:"dueCount"`
	DueWithoutTimestamp int    `json:"dueWithoutTimestamp"`
	OldestDueAge        *int64 `json:"oldestDueAgeMs"`
	UnsampledCount      int    `json:"unsampledCount"`
	LatestSample        *int64 `json:"latestSampleAt"`
	AgeP50              *int64 `json:"ageP50Ms"`
	AgeP95              *int64 `json:"ageP95Ms"`
	ages                []int64
}

func (s *queueSampleStats) add(t queueSampleTiming, at int64) {
	s.Sources++
	if (t.Due == nil || *t.Due <= at) && (t.Lease == nil || *t.Lease <= at) {
		s.DueCount++
		if t.Due == nil || *t.Due == 0 {
			s.DueWithoutTimestamp++
		} else {
			age := at - *t.Due
			if s.OldestDueAge == nil || age > *s.OldestDueAge {
				s.OldestDueAge = &age
			}
		}
	}
	if t.Sampled == nil {
		s.UnsampledCount++
		return
	}
	if s.LatestSample == nil || *t.Sampled > *s.LatestSample {
		s.LatestSample = t.Sampled
	}
	s.ages = append(s.ages, max(int64(0), at-*t.Sampled))
}

func (s *queueSampleStats) percentiles() {
	if n := len(s.ages); n > 0 {
		slices.Sort(s.ages)
		s.AgeP50 = &s.ages[(n*50-1)/100]
		s.AgeP95 = &s.ages[(n*95-1)/100]
	}
}

func (q *request) samplingQueueMetrics() (any, error) {
	at := now()
	rows, err := q.db().QueryContext(q.Context(), `select l.monitor_enabled,o.next_at,o.lease_until,o.checked_at,l.enabled,l.next_at,l.lease_until,l.succeeded_at
  from service_log_sources l join service_monitors m on m.id=l.monitor_id join servers h on h.id=l.server_id
  left join projects p on p.id=m.project_id left join services s on s.id=m.service_id
  left join service_monitor_observations o on o.location_id=l.id
  where p.deleted_at is null and s.archived_at is null and h.is_active=1 and l.removed_at is null and (l.enabled=1 or l.monitor_enabled=1)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var states, logs queueSampleStats
	for rows.Next() {
		var stateOn, logOn bool
		var state, log queueSampleTiming
		if err := rows.Scan(&stateOn, &state.Due, &state.Lease, &state.Sampled, &logOn, &log.Due, &log.Lease, &log.Sampled); err != nil {
			return nil, err
		}
		if stateOn {
			states.add(state, at)
		}
		if logOn {
			logs.add(log, at)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	states.percentiles()
	logs.percentiles()
	return object{"asOf": at, "state": states, "logs": logs}, nil
}
