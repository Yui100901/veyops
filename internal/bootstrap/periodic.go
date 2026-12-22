package bootstrap

import (
	"context"
	"log"
	"time"

	"github.com/Yui100901/veyops/internal/modules"
)

type scanSet struct {
	plan  *modules.Plan
	names map[string]bool
}

func newScanSet(plan *modules.Plan) *scanSet { return &scanSet{plan, map[string]bool{}} }
func (s *scanSet) add(name string, dst *[]func(context.Context), interval time.Duration, scan func(context.Context, int64) error) {
	if modules.Owner("timer", name) == "" {
		panic("unregistered timer " + name)
	}
	if !s.plan.Potential().Allows("timer", name) {
		return
	}
	if s.names[name] {
		panic("duplicate timer " + name)
	}
	s.names[name] = true
	if s.plan == nil {
		*dst = append(*dst, periodicScan(interval, scan))
		return
	}
	*dst = append(*dst, func(ctx context.Context) {
		var next time.Time
		for ctx.Err() == nil {
			changed := s.plan.Changed()
			if !s.plan.Allows("timer", name) {
				next = time.Time{}
				select {
				case <-ctx.Done():
					return
				case <-changed:
					continue
				}
			}
			if wait := time.Until(next); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-changed:
					timer.Stop()
					continue
				case <-timer.C:
				}
			}
			// A generation change can wake every loop. Keep the due time for
			// unaffected scans and never start a second copy while one is active.
			err := func() error {
				defer s.plan.Admit()()
				if !s.plan.Allows("timer", name) || ctx.Err() != nil {
					return nil
				}
				next = time.Now().Add(interval)
				return scan(ctx, time.Now().UnixMilli())
			}()
			if err != nil && ctx.Err() == nil {
				log.Printf("maintenance scan %s: %v", name, err)
			}
		}
	})
}

func periodicScan(interval time.Duration, scan func(context.Context, int64) error) func(context.Context) {
	return func(ctx context.Context) {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			if err := scan(ctx, time.Now().UnixMilli()); err != nil && ctx.Err() == nil {
				log.Printf("maintenance scan: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}
}
