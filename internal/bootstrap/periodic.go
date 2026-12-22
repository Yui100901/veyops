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
	if !s.plan.Allows("timer", name) {
		return
	}
	if s.names[name] {
		panic("duplicate timer " + name)
	}
	s.names[name] = true
	*dst = append(*dst, periodicScan(interval, scan))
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
