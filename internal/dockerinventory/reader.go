// Package dockerinventory exposes read-only operations on one explicitly bound Engine socket.
package dockerinventory

import (
	"context"
	"errors"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
)

type Reader struct {
	client *moby.Client
	reader engine.Reader
}
type Dial = dockerendpoint.Dial

func Open(socket string, dial Dial) (*Reader, error) {
	c, e := dockerendpoint.Open(socket, dial)
	if e != nil {
		return nil, e
	}
	return &Reader{c, engine.Reader{Client: c}}, nil
}
func (r *Reader) Close() error { return r.client.Close() }

var ContainerID = regexp.MustCompile("^[0-9a-f]{64}$")
var ImageID = regexp.MustCompile("^sha256:[0-9a-f]{64}$")

type Image struct {
	ID        string           `json:"imageId"`
	EngineID  string           `json:"engineId,omitempty"`
	Tags      []string         `json:"tags"`
	Digests   []string         `json:"digests"`
	Size      string           `json:"size"`
	Created   string           `json:"createdAt"`
	Artifacts []map[string]any `json:"artifacts"`
}

func names(values []string, ignore string) []string {
	out := []string{}
	for _, v := range values {
		if v != ignore {
			out = append(out, v)
		}
	}
	return out
}
func size(n int64) string {
	v := float64(n)
	unit := ""
	for _, u := range []string{"K", "M", "G", "T", "P", "E"} {
		if v < 1000 {
			break
		}
		v /= 1000
		unit = u
	}
	return strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 2, 64), "0"), ".") + unit + "B"
}
func (r *Reader) Images(ctx context.Context) ([]Image, error) {
	// Restricted sockets can list images even when they deny daemon info.
	// In that case the response contains no daemon-bound association evidence.
	before, firstErr := r.client.Info(ctx, moby.InfoOptions{})
	rows, e := r.reader.ListImages(ctx)
	if e != nil {
		return nil, e
	}
	var engineID string
	if len(rows) != 0 && firstErr == nil && before.Info.ID != "" {
		after, err := r.client.Info(ctx, moby.InfoOptions{})
		if err == nil && before.Info.ID == after.Info.ID {
			engineID = before.Info.ID
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]Image, 0, len(rows))
	for _, v := range rows {
		if !ImageID.MatchString(v.ID) || v.Size < 0 {
			return nil, errors.New("invalid image identity")
		}
		out = append(out, Image{ID: v.ID, EngineID: engineID, Tags: names(v.RepoTags, "<none>:<none>"), Digests: names(v.RepoDigests, "<none>@<none>"), Size: size(v.Size), Created: time.Unix(v.Created, 0).UTC().Format("2006-01-02T15:04:05.000Z")})
	}
	return out, nil
}

type Instance struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Image        string           `json:"image"`
	Status       string           `json:"status"`
	Active       bool             `json:"active"`
	Detail       string           `json:"detail"`
	Type         string           `json:"type"`
	Project      string           `json:"composeProject,omitempty"`
	Service      string           `json:"-"`
	Runtime      string           `json:"-"`
	Associations []map[string]any `json:"associations"`
}

var failed = regexp.MustCompile(`(?i)\(unhealthy\)|^Exited \([1-9][0-9]*\)`)

// TransferContainers returns the mount destinations used by the backup picker.
func (r *Reader) TransferContainers(ctx context.Context) ([]map[string]any, error) {
	rows, err := r.reader.ListContainers(ctx, true)
	if err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0, len(rows))
	for _, v := range rows {
		name := ""
		if len(v.Names) > 0 {
			name = strings.TrimPrefix(v.Names[0], "/")
		}
		if name == "" {
			name = v.ID
		}
		item := map[string]any{"id": v.ID, "name": name, "state": string(v.State)}
		if v.Mounts != nil {
			mounts := make([]map[string]any, 0, len(v.Mounts))
			for _, m := range v.Mounts {
				row := map[string]any{"type": string(m.Type), "destination": m.Destination, "writable": m.RW}
				if m.Name != "" {
					row["name"] = m.Name
				}
				mounts = append(mounts, row)
			}
			item["mounts"] = mounts
		}
		result = append(result, item)
	}
	return result, nil
}

// BoundContainers accepts an observation only while the socket serves the recorded daemon.
func (r *Reader) BoundContainers(ctx context.Context, engine string) ([]Instance, error) {
	check := func() error {
		info, err := r.client.Info(ctx, moby.InfoOptions{})
		if err != nil {
			return err
		}
		if engine == "" || info.Info.ID != engine {
			return errors.New("Docker engine identity changed")
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	items, err := r.Containers(ctx)
	if err != nil {
		return nil, err
	}
	return items, check()
}
func (r *Reader) Containers(ctx context.Context) ([]Instance, error) {
	rows, e := r.reader.ListContainers(ctx, true)
	if e != nil {
		return nil, e
	}
	out := make([]Instance, 0, len(rows))
	for _, v := range rows {
		if !ContainerID.MatchString(v.ID) || len(v.Names) == 0 {
			return nil, errors.New("invalid container identity")
		}
		state := string(v.State)
		status := "UNKNOWN"
		switch {
		case state == "restarting":
			status = "RESTARTING"
		case state == "dead" || failed.MatchString(v.Status):
			status = "FAILED"
		case state == "running":
			status = "RUNNING"
		case slices.Contains([]string{"exited", "created", "paused", "removing"}, state):
			status = "STOPPED"
		}
		out = append(out, Instance{ID: v.ID, Name: strings.TrimPrefix(v.Names[0], "/"), Image: v.Image, Status: status, Active: slices.Contains([]string{"running", "paused", "restarting"}, state), Detail: v.Status, Type: "DOCKER", Project: v.Labels["com.docker.compose.project"], Service: v.Labels["com.docker.compose.service"], Runtime: v.Labels["io.veyops.service"], Associations: []map[string]any{}})
	}
	slices.SortStableFunc(out, func(a, b Instance) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
func (r *Reader) inspect(ctx context.Context, id string) (container.InspectResponse, error) {
	if !ContainerID.MatchString(id) {
		return container.InspectResponse{}, errors.New("invalid container ID")
	}
	v, e := r.reader.InspectContainer(ctx, id)
	if e == nil && (v.ID != id || v.Config == nil || v.HostConfig == nil) {
		return container.InspectResponse{}, errors.New("container identity changed")
	}
	return v, e
}
func (r *Reader) ImageDetail(ctx context.Context, id string) (map[string]any, error) {
	if !ImageID.MatchString(id) {
		return nil, errors.New("invalid image ID")
	}
	inspected, e := r.client.ImageInspect(ctx, id)
	if e != nil {
		return nil, e
	}
	v := inspected.InspectResponse
	if v.ID != id {
		return nil, errors.New("image identity changed")
	}
	history, e := r.client.ImageHistory(ctx, id)
	if e != nil {
		return nil, e
	}
	rows, e := r.reader.ListContainers(ctx, true)
	if e != nil {
		return nil, e
	}
	users := []map[string]any{}
	for _, c := range rows {
		if c.ImageID == id {
			name := c.ID
			if len(c.Names) > 0 {
				name = strings.TrimPrefix(c.Names[0], "/")
			}
			users = append(users, map[string]any{"id": c.ID, "name": name, "state": c.State})
		}
	}
	layers := []map[string]any{}
	for _, h := range history.Items {
		layer := map[string]any{"id": nil, "size": nil, "created": nil}
		if ImageID.MatchString(h.ID) {
			layer["id"] = h.ID
		}
		if h.Size >= 0 {
			layer["size"] = h.Size
		}
		if h.Created > 0 {
			layer["created"] = h.Created
		}
		layers = append(layers, layer)
	}
	return map[string]any{"platform": strings.Join(names([]string{v.Os, v.Architecture, v.Variant}, ""), "/"), "observedAt": time.Now().UnixMilli(), "containers": users, "history": layers}, nil
}
