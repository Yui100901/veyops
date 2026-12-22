package graphadvance

import (
	"context"
	"database/sql"
	"maps"

	"github.com/Yui100901/veyops/internal/flowsteps"
)

func (run *execution) iterate(ctx context.Context, tx *sql.Tx, n *nodeRun, def object, now int64) error {
	c := obj(def["iteration"])
	probe := obj(c["probe"])
	step, why := flowsteps.Probe(c, nil)
	if why != "" || run.deadline() == 0 {
		return ErrUnsupported
	}
	limit := int(seconds(c["maxAttempts"], flowsteps.MaxRounds))
	started := n.started
	if !started.Valid {
		started = millis(now)
	}
	out, err := n.waitingOutput()
	if err != nil {
		return err
	}
	rounds := list(out["rounds"])
	if n.status == "WAITING" {
		wake := seconds(out["wakeAt"], 1<<53)
		if len(rounds) == 0 || int(seconds(out["attempts"], flowsteps.MaxRounds)) != len(rounds) || len(rounds) >= limit || wake == 0 {
			return ErrUnsupported
		}
		if wake > now {
			return nil
		}
	}
	args := object{}
	maps.Copy(args, obj(probe["settings"]))
	if values := list(c["items"]); len(values) > 0 {
		args["value"] = values[len(rounds)]
	}
	if flowsteps.Check(step.Inputs, args, true) != "" {
		return ErrUnsupported
	}
	result, e := step.Pure(args)
	if e != nil || flowsteps.Check(step.Outputs, result, true) != "" {
		return n.write(ctx, tx, "FAILED", "只读检查未返回约定的结果。", out, started, millis(now), nil)
	}
	key := text(c["key"])
	f, _ := flowsteps.FieldByKey(step.Outputs, key)
	value := result[key]
	quality := text(result["quality"])
	if quality == "" {
		quality = "GOOD"
		if value == nil {
			quality = "MISSING"
		}
	}
	if flowsteps.Sensitive(value) || flowsteps.Sensitive(quality) {
		return n.write(ctx, tx, "FAILED", "检查输出包含敏感内容。", out, started, millis(now), nil)
	}
	matched := compareInput(c, f.Type, value, quality)
	receipt := object{"number": len(rounds) + 1, "at": now, "quality": quality, "matched": matched}
	if quality == "GOOD" {
		receipt["value"] = value
	}
	rounds = append(rounds, receipt)
	out = object{"rounds": rounds, "attempts": len(rounds), "matched": matched, "deadline": run.deadline()}
	if !matched && len(rounds) < limit {
		out["wakeAt"] = min(now+seconds(c["intervalSeconds"], 3600)*1000, run.deadline())
		return n.write(ctx, tx, "WAITING", "等待下一轮只读检查。", out, started, sql.NullInt64{}, nil)
	}
	match, summary := "CASE:EXHAUSTED", "已达到次数上限，进入未满足出口。"
	if matched {
		match, summary = "CASE:MET", "检查条件已满足。"
	}
	if err := run.route.choose(n.key, match); err != nil {
		return err
	}
	out["branchId"] = match
	return n.write(ctx, tx, "SUCCESS", summary, out, started, millis(now), nil)
}
