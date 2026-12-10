package bootstrap

import (
	"context"
	"log"
	"time"
)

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
