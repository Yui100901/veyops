package deliveryexec

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/containerd/errdefs"
	moby "github.com/moby/moby/client"
)

type RuntimeRequest struct {
	Project    string
	EngineID   string
	Standalone bool
	Expected   []string
}
type Replica struct {
	Name      string `json:"name"`
	Service   string `json:"service"`
	ImageID   string `json:"imageId"`
	Reference string `json:"reference"`
}
type RuntimeEvidence struct {
	Replicas  []Replica         `json:"replicas"`
	Platforms map[string]string `json:"platforms"`
}

var runtimeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
var runtimeReference = regexp.MustCompile(`^[a-zA-Z0-9._:@/-]{1,512}$`)
var runtimePlatform = regexp.MustCompile(`^[a-z0-9_]+/[a-z0-9_]+(/[a-z0-9_.-]+)?$`)

func runningMembers(ctx context.Context, c *moby.Client, filters moby.Filters) ([]string, error) {
	rows, err := c.ContainerList(ctx, moby.ContainerListOptions{Limit: 101, Filters: filters})
	if err != nil {
		return nil, err
	}
	if len(rows.Items) > 100 {
		return nil, errors.New("too many running instances")
	}
	ids := make([]string, 0, len(rows.Items))
	for _, r := range rows.Items {
		if !dockerinventory.ContainerID.MatchString(r.ID) {
			return nil, errors.New("invalid container ID")
		}
		ids = append(ids, r.ID)
	}
	slices.Sort(ids)
	return ids, nil
}

func ReadRuntime(ctx context.Context, c *moby.Client, req RuntimeRequest) (*RuntimeEvidence, error) {
	if !runtimeName.MatchString(req.Project) || len(req.Expected) > 100 {
		return nil, errors.New("invalid runtime evidence request")
	}
	required := make(map[string]bool)
	for _, id := range req.Expected {
		if !imageDigest.MatchString(id) {
			return nil, errors.New("invalid expected image ID")
		}
		required[id] = true
	}
	if err := daemon(ctx, c, req.EngineID); err != nil {
		return nil, err
	}
	filters := moby.Filters{}.Add("status", "running")
	if req.Standalone {
		filters = filters.Add("name", "^/"+regexp.QuoteMeta(req.Project)+"$")
	} else {
		filters = filters.Add("label", projectLabel+"="+req.Project)
	}
	before, err := runningMembers(ctx, c, filters)
	if err != nil {
		return nil, err
	}
	out := &RuntimeEvidence{Replicas: []Replica{}, Platforms: make(map[string]string)}
	names := make(map[string]bool)
	for _, id := range before {
		ctn, err := lookup(ctx, c, id)
		if err != nil {
			return nil, err
		}
		if ctn == nil || ctn.ID != id {
			return nil, errors.New("container identity changed")
		}
		labels := ctn.Config.Labels
		name := strings.TrimPrefix(ctn.Name, "/")
		service := name
		if req.Standalone {
			if name != req.Project {
				return nil, errors.New("container name changed")
			}
		} else {
			if labels[projectLabel] != req.Project {
				return nil, errors.New("compose project changed")
			}
			oneoff := labels["com.docker.compose.oneoff"]
			if strings.EqualFold(oneoff, "true") {
				continue
			}
			if !strings.EqualFold(oneoff, "false") {
				return nil, errors.New("unknown compose membership")
			}
			service = labels[serviceLabel]
		}
		if !runtimeName.MatchString(service) || !runtimeName.MatchString(name) || names[name] || !ctn.State.Running || !imageDigest.MatchString(ctn.Image) || !runtimeReference.MatchString(ctn.Config.Image) {
			return nil, errors.New("invalid running container evidence")
		}
		names[name] = true
		required[ctn.Image] = true
		out.Replicas = append(out.Replicas, Replica{Name: name, Service: service, ImageID: ctn.Image, Reference: ctn.Config.Image})
	}
	for id := range required {
		image, err := c.ImageInspect(ctx, id)
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if image.ID != id {
			return nil, errors.New("image identity changed")
		}
		if image.Os == "" || image.Architecture == "" {
			continue
		}
		platform := image.Os + "/" + image.Architecture
		if image.Variant != "" {
			platform += "/" + image.Variant
		}
		if !runtimePlatform.MatchString(platform) {
			return nil, errors.New("invalid image platform")
		}
		out.Platforms[id] = platform
	}
	after, err := runningMembers(ctx, c, filters)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(before, after) {
		return nil, errors.New("running instances changed while sampling")
	}
	if err := daemon(ctx, c, req.EngineID); err != nil {
		return nil, err
	}
	return out, nil
}
