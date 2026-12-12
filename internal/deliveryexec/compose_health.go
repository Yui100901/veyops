package deliveryexec

import (
	"context"
	"errors"
	moby "github.com/moby/moby/client"
	"slices"
	"strings"
)

// Read the membership twice to avoid attributing a replaced instance to the release.
func ComposeHealth(ctx context.Context, c *moby.Client, b Binding) (bool, error) {
	if err := daemon(ctx, c, b.EngineID); err != nil {
		return false, err
	}
	members := func() ([]string, error) {
		rows, e := c.ContainerList(ctx, moby.ContainerListOptions{All: true, Limit: 101, Filters: moby.Filters{}.Add("label", projectLabel+"="+b.Plan.Project)})
		if e != nil {
			return nil, e
		}
		if len(rows.Items) > 100 {
			return nil, errors.New("Compose 实例超过采样上限")
		}
		out := make([]string, 0, len(rows.Items))
		for _, r := range rows.Items {
			out = append(out, r.ID)
		}
		slices.Sort(out)
		return out, nil
	}
	initial, err := members()
	if err != nil {
		return false, err
	}
	want := map[string]bool{}
	for _, s := range b.Plan.Services {
		want[s.Name] = true
	}
	seen := map[string]bool{}
	running, healthy := false, true
	for _, id := range initial {
		ctn, e := lookup(ctx, c, id)
		if e != nil {
			return false, e
		}
		if ctn == nil || ctn.ID != id || ctn.Config.Labels[projectLabel] != b.Plan.Project {
			return false, errors.New("Compose 实例身份已变化")
		}
		name := ctn.Config.Labels[serviceLabel]
		if !want[name] || strings.EqualFold(ctn.Config.Labels["com.docker.compose.oneoff"], "true") {
			continue
		}
		if pin := b.Pins[ctn.Config.Image]; len(b.Pins) > 0 && (pin == "" || pin != ctn.Image) {
			return false, errors.New("运行实例与已确认镜像不符")
		}
		seen[name] = true
		s := ctn.State
		if s.Status == "running" && s.ExitCode == 0 && (s.Health == nil || s.Health.Status == "healthy") {
			running = true
		} else if !(s.Status == "exited" && s.ExitCode == 0 && s.Health == nil) {
			healthy = false
		}
	}
	end, e := members()
	if e != nil {
		return false, e
	}
	if !slices.Equal(initial, end) {
		return false, errors.New("核验期间 Compose 实例发生变化")
	}
	return healthy && running && len(want) > 0 && len(seen) == len(want), nil
}
