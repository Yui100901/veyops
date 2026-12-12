package main

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"

	"github.com/Yui100901/veyops/internal/schedule"
)

// Preview requests three slots and dispatch requests the first future slot.
func graphCronSlots(args []string, out io.Writer) error {
	after, err := strconv.ParseInt(args[2], 10, 64)
	if err != nil || after < -8640000000000000 || after > 8640000000000000 {
		return errors.New("执行图调度时间无效")
	}
	count, err := strconv.Atoi(args[3])
	if err != nil || count < 1 || count > 3 {
		return errors.New("执行图调度预览数量无效")
	}
	enc := json.NewEncoder(out)
	calendar, err := schedule.Parse(args[0], args[1])
	if err != nil {
		return enc.Encode([]int64{})
	}
	slots := make([]int64, 0, count)
	for range count {
		after, err = calendar.Next(after)
		if err != nil {
			return enc.Encode([]int64{})
		}
		slots = append(slots, after)
	}
	return enc.Encode(slots)
}
