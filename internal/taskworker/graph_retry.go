package taskworker

import (
	"context"
	"slices"
	"time"
)

// Only the final, explicitly repeatable CHECK or plain BUILD command is
// eligible. Installation, materialization, checkout and capture stay single-shot.
type GraphRetry struct {
	Safe      bool  `json:"safeToRepeat"`
	Count     int   `json:"count"`
	Backoff   int   `json:"backoffSeconds"`
	ExitCodes []int `json:"exitCodes"`
}

func (p *GraphRetry) Valid() bool {
	if p == nil || !p.Safe || p.Count < 1 || p.Count > 3 || p.Backoff < 1 || p.Backoff > 60 || len(p.ExitCodes) == 0 || len(p.ExitCodes) > 8 {
		return false
	}
	for i, code := range p.ExitCodes {
		// 125 is reserved for the workspace guard. Do not replay shell
		// launch errors, signals or SSH transport errors.
		if code < 1 || code > 124 || slices.Contains(p.ExitCodes[:i], code) {
			return false
		}
	}
	return true
}

func (g *GraphCommand) retryDelay(s Step, r Result, attempt int) time.Duration {
	if g == nil || g.Retry == nil || !g.Retry.Valid() || g.Cleanup || g.Checkout || g.Build != nil ||
		attempt >= g.Retry.Count || (s.Key != "script" && s.Key != "build") ||
		r.Status != "FAILED" || r.Phase != "DISPATCHED" || r.Exit == nil || !slices.Contains(g.Retry.ExitCodes, *r.Exit) {
		return 0
	}
	return time.Second * time.Duration(g.Retry.Backoff<<attempt)
}

func (g *GraphCommand) stepContext(ctx context.Context, seconds int) (context.Context, context.CancelFunc) {
	stop := time.Now().Add(time.Duration(seconds) * time.Second)
	if g != nil && g.Deadline > 0 && g.Deadline < stop.UnixMilli() {
		stop = time.UnixMilli(g.Deadline)
	}
	return context.WithDeadline(ctx, stop)
}
