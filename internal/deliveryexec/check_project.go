package deliveryexec

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	moby "github.com/moby/moby/client"
)

// A completed one-shot dependency may be stopped. Require all other Compose
// members to have a consistent working directory and at least one pinned
// application image. Control-plane labels are never enough on their own.
func CheckProjectRelease(ctx context.Context, c *moby.Client, project, directory string, pin ComposeVersion) error {
	invalid := errors.New("无法确认 Compose 发布身份")
	if !runtimeName.MatchString(project) || !path.IsAbs(directory) || directory == "/" || path.Clean(directory) != directory || pin.ComposeProject != project || !imageDigest.MatchString(pin.ImageID) || !engineName.MatchString(pin.DockerEngineID) {
		return invalid
	}
	if err := daemon(ctx, c, pin.DockerEngineID); err != nil {
		return err
	}
	members := func() ([]string, error) {
		rows, err := c.ContainerList(ctx, moby.ContainerListOptions{All: true, Limit: 101, Filters: moby.Filters{}.Add("label", projectLabel+"="+project)})
		if err != nil {
			return nil, err
		}
		if len(rows.Items) < 1 || len(rows.Items) > 100 {
			return nil, invalid
		}
		ids := make([]string, 0, len(rows.Items))
		for _, m := range rows.Items {
			if !dockerinventory.ContainerID.MatchString(m.ID) {
				return nil, invalid
			}
			ids = append(ids, m.ID)
		}
		slices.Sort(ids)
		return ids, nil
	}
	before, err := members()
	if err != nil {
		return err
	}
	matched := false
	for _, id := range before {
		ctr, err := lookup(ctx, c, id)
		if err != nil || ctr == nil || ctr.ID != id || ctr.Config.Labels[projectLabel] != project {
			return invalid
		}
		labels := ctr.Config.Labels
		once := labels["com.docker.compose.oneoff"]
		if strings.EqualFold(once, "true") {
			continue
		}
		if !strings.EqualFold(once, "false") || labels["com.docker.compose.project.working_dir"] != directory ||
			ctr.State.Status != "running" && (ctr.State.Status != "exited" || ctr.State.ExitCode != 0) {
			return invalid
		}
		matched = matched || ctr.Image == pin.ImageID
	}
	if !matched {
		return invalid
	}
	after, err := members()
	if err != nil || !slices.Equal(before, after) {
		return invalid
	}
	return daemon(ctx, c, pin.DockerEngineID)
}
