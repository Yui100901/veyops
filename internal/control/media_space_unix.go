//go:build !windows

package control

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strconv"
)

// POSIX df -P uses a single record even for long device and mount names.
var dfAvailable = regexp.MustCompile(`(?m)^.+?[[:blank:]]+[0-9]+[[:blank:]]+[0-9]+[[:blank:]]+(-?[0-9]+)[[:blank:]]+[0-9]+%[[:blank:]]`)

func tempFreeBytes(ctx context.Context, dir string) (int64, error) {
	cmd := exec.CommandContext(ctx, "df", "-Pk", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	match := dfAvailable.FindSubmatch(out)
	if match == nil {
		return 0, errors.New("invalid filesystem capacity")
	}
	kib, err := strconv.ParseInt(string(match[1]), 10, 64)
	if err != nil {
		return 0, err
	}
	return min(max(kib, 0), math.MaxInt64/1024) * 1024, nil
}
