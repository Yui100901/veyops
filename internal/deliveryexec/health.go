package deliveryexec

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"
)

type Probe struct {
	ExitCode *int
	Signal   string
}
type Observation struct {
	Health string `json:"health"`
	Exit   *int   `json:"probeExitCode"`
	Reason string `json:"healthReason,omitempty"`
}

func Observe(p Probe) Observation {
	if p.Signal != "" || p.ExitCode == nil {
		return Observation{Health: "UNKNOWN", Reason: "健康探针未正常退出"}
	}
	n := *p.ExitCode
	switch n {
	case 0:
		return Observation{Health: "HEALTHY", Exit: &n}
	case 10:
		return Observation{Health: "UNHEALTHY", Exit: &n}
	case 90:
		return Observation{Health: "UNKNOWN", Reason: "无法进入已确认的发布目录"}
	case 126:
		return Observation{Health: "UNKNOWN", Exit: &n, Reason: "探针命令无法执行"}
	case 127:
		return Observation{Health: "UNKNOWN", Exit: &n, Reason: "缺少探针所需命令"}
	default:
		return Observation{Health: "UNKNOWN", Exit: &n, Reason: "探针退出码未明确报告应用健康状态"}
	}
}

type HealthPlan struct{ Attempts, IntervalSeconds, Count int }
type HealthStep struct {
	Outcome string `json:"outcome,omitempty"`
	Check   *int   `json:"check,omitempty"`
	Attempt int    `json:"attempt,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

// The Worker executes each authorized remote probe using the existing session and log redactor.
// A transport error is indeterminate and must never be retried as an unhealthy result.
func Health(ctx context.Context, plan HealthPlan, read *json.Decoder, write io.Writer) error {
	if plan.Attempts < 1 || plan.Attempts > 100 || plan.IntervalSeconds < 0 || plan.IntervalSeconds > 3600 || plan.Count < 0 || plan.Count > 3 {
		return errors.New("健康检查策略无效")
	}
	enc := json.NewEncoder(write)
	for n := 1; n <= plan.Attempts; n++ {
		passed := true
		for i := 0; i < plan.Count; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := enc.Encode(HealthStep{Check: &i, Attempt: n}); err != nil {
				return err
			}
			var r struct{ Outcome string }
			if err := read.Decode(&r); err != nil {
				return err
			}
			if r.Outcome == "pass" {
				continue
			}
			if r.Outcome != "unhealthy" {
				if r.Outcome != "unknown" {
					return errors.New("健康探针回执无效")
				}
				return enc.Encode(HealthStep{Done: true, Outcome: "unknown"})
			}
			passed = false
			break
		}
		if passed {
			return enc.Encode(HealthStep{Done: true, Outcome: "pass"})
		}
		if n < plan.Attempts {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(plan.IntervalSeconds) * time.Second):
			}
		}
	}
	return enc.Encode(HealthStep{Done: true, Outcome: "unhealthy"})
}
