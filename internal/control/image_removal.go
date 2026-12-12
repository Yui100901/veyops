package control

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/moby/moby/client"
)

type imageRemoval struct {
	Server    string   `json:"serverId"`
	ID        string   `json:"imageId"`
	Reference string   `json:"reference"`
	Tags      []string `json:"tags"`
	Digests   []string `json:"digests"`
	Reasons   []string `json:"reasons"`
	Identity  string   `json:"identity"`
}

// Preview and execution share the same inventory checks. Read each of the
// potentially large lists once per daemon, even for a multi-image preview.
func imageRemovalInventory(ctx context.Context, c *client.Client, engine string, selected []imageSelection) ([]imageRemoval, error) {
	images, err := c.ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		return nil, err
	}
	users, err := c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	if len(images.Items) > 2000 || len(users.Items) > 3000 {
		return nil, imageConflict("单机引用超过核查上限")
	}
	usage, err := c.DiskUsage(ctx, client.DiskUsageOptions{Images: true, Verbose: true})
	if err != nil {
		return nil, err
	}
	return assessImages(engine, selected, images, users, usage), nil
}

func assessImages(engine string, selected []imageSelection, images client.ImageListResult, users client.ContainerListResult, usage client.DiskUsageResult) []imageRemoval {
	out := make([]imageRemoval, len(selected))
	for i, s := range selected {
		r := &out[i]
		*r = imageRemoval{Server: s.server, ID: s.id, Reference: s.ref, Tags: []string{}, Digests: []string{}, Reasons: []string{}}
		for _, u := range users.Items {
			if !dockerinventory.ImageID.MatchString(u.ImageID) || u.ImageID == s.id {
				r.Reasons = append(r.Reasons, "仍有容器引用镜像或容器镜像身份未知")
				break
			}
		}
		for _, im := range usage.Images.Items {
			if im.ID == s.id && im.Containers > 0 {
				r.Reasons = append(r.Reasons, "引擎报告仍有容器引用镜像")
				break
			}
		}
		for _, im := range images.Items {
			if im.ParentID == s.id {
				r.Reasons = append(r.Reasons, "其他镜像依赖此父镜像")
			}
			if im.ID != s.id {
				continue
			}
			r.Tags = slices.DeleteFunc(append([]string{}, im.RepoTags...), func(t string) bool { return t == "<none>:<none>" })
			r.Digests = append([]string{}, im.RepoDigests...)
			slices.Sort(r.Tags)
			slices.Sort(r.Digests)
			r.Identity = selectionHash([]any{engine, im.ID, r.Tags, r.Digests, im.Created})
			if len(r.Tags) > 1 || len(r.Digests) > 1 {
				r.Reasons = append(r.Reasons, "存在多个镜像标签或摘要，请先核对引用")
			}
			for k := range im.Labels {
				if strings.HasPrefix(k, "io.veyops.") || k == "com.docker.swarm.service.id" {
					r.Reasons = append(r.Reasons, "管理标签保护此镜像")
					break
				}
			}
		}
		if r.Identity == "" {
			r.Reasons = append(r.Reasons, "预览的镜像已不存在")
		}
		r.Reasons = distinct(r.Reasons)
	}
	return out
}

func (q *request) reviewImageRemovals(c *client.Client, engine string, selected []imageSelection) ([]imageRemoval, error) {
	rows, err := imageRemovalInventory(q.Context(), c, engine, selected)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		r := &rows[i]
		if r.Identity == "" {
			continue
		}
		actual, err := inspectOptional(q.Context(), c, r.Reference)
		if err != nil {
			return nil, err
		}
		if actual.ID != r.ID {
			r.Reasons = append(r.Reasons, "所选标签已改指或不存在")
			continue
		}
		for _, check := range []error{q.imageWritable(r.Server, r.Reference, actual), q.platformImageRefs(engine, r.ID)} {
			if check == nil {
				continue
			}
			var reason imageConflict
			if !errors.As(check, &reason) {
				return nil, check
			}
			r.Reasons = append(r.Reasons, string(reason))
		}
	}
	return rows, nil
}
