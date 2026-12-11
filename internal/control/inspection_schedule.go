package control

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

type inspectionSlot struct {
	group, owner           string
	version, due, interval int64
}

func (q *request) finishInspectionSlot(slot inspectionSlot) (bool, error) {
	at := now()
	interval := slot.interval * 60000
	next := slot.due + ((max(at, slot.due)-slot.due)/interval+1)*interval
	r, e := q.exec("update configuration_baselines set next_at=? where group_id=? and current_version=1 and version=? and interval_minutes=? and next_at=? and exists(select 1 from configuration_schedule_guard where id=1 and owner=? and expires_at>?)", next, slot.group, slot.version, slot.interval, slot.due, slot.owner, at)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	return n == 1, e
}

func (q *request) sampleInspectionSlot(s inspectionSlot) error {
	var p inspectionPlan
	_, err := q.jobTransaction(func() (any, error) {
		var e error
		p, e = q.prepareInspection(object{"groupId": s.group, "expectedBaselineVersion": float64(s.version)}, &s)
		return nil, e
	})
	if err != nil {
		return err
	}
	samples, err := q.sampleInspection(p)
	if err != nil {
		return err
	}
	_, err = q.jobTransaction(func() (any, error) { return q.saveInspection(p, samples) })
	return err
}

// A short renewable owner lease covers one sweep. Advancing the original time
// slot and writing its report use a single transaction, guarded by the owner,
// baseline version, original deadline and interval.
func (a *API) SampleDueConfigurations(ctx context.Context, tick int64) error {
	owner := uuid.NewString()
	q := a.recoveryRequest(ctx)
	r, e := q.exec("update configuration_schedule_guard set owner=?,expires_at=? where id=1 and expires_at<=? and exists(select 1 from configuration_baselines where current_version=1 and interval_minutes>0 and next_at<=?)", owner, now()+45000, now(), tick)
	if e != nil {
		return e
	}
	n, e := r.RowsAffected()
	if n == 0 || e != nil {
		return e
	}
	sweep, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(12 * time.Second)
		defer ticker.Stop()
		heartbeat := a.recoveryRequest(sweep)
		for {
			select {
			case <-sweep.Done():
				return
			case <-ticker.C:
				at := now()
				r, e := heartbeat.exec("update configuration_schedule_guard set expires_at=? where id=1 and owner=? and expires_at>?", at+45000, owner, at)
				if e != nil {
					stop()
					return
				}
				count, e := r.RowsAffected()
				if e != nil || count != 1 {
					stop()
					return
				}
			}
		}
	}()
	defer func() {
		stop()
		<-done
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = a.recoveryRequest(cleanup).exec("update configuration_schedule_guard set owner=null,expires_at=0 where id=1 and owner=?", owner)
	}()
	scan := a.recoveryRequest(sweep)
	var firstErr error
	after := ""
	for {
		rows, e := scan.rows("select group_id,version,next_at,interval_minutes from configuration_baselines where current_version=1 and interval_minutes>0 and next_at<=? and group_id>? order by group_id limit 20", tick, after)
		if e != nil {
			return e
		}
		if len(rows) == 0 {
			return firstErr
		}
		for _, row := range rows {
			after = field(row, "group_id")
			e = scan.sampleInspectionSlot(inspectionSlot{after, owner, row["version"].(int64), row["next_at"].(int64), row["interval_minutes"].(int64)})
			if sweep.Err() != nil {
				return sweep.Err()
			}
			var p *problem
			if e != nil && !errors.As(e, &p) && firstErr == nil {
				firstErr = e
			}
		}
	}
}
