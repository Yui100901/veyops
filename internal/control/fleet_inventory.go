package control

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/moby/moby/client"
)

// The same database references apply to a manual image deletion, a fleet
// inventory and the final read under the daemon lock. Never truncate a
// protection set and then infer that a missing entry is safe to delete.
func (q *request) fleetReferences(engine string) (map[string][]string, error) {
	refs := map[string][]string{}
	add := func(kind, name, why string) {
		if name != "" {
			key := kind + ":" + name
			refs[key] = append(refs[key], why)
		}
	}
	pins, err := q.rows("select kind,name from docker_fleet_pins where engine_id=?", engine)
	if err != nil {
		return nil, err
	}
	for _, r := range pins {
		add(field(r, "kind"), field(r, "name"), "人工保护")
	}
	packages, err := q.rows("select name,summary_json from docker_app_packages limit 2001")
	if err != nil {
		return nil, err
	}
	if len(packages) > 2000 {
		return nil, imageConflict("应用包引用超过读取上限")
	}
	for _, r := range packages {
		var data struct {
			Engine  string
			Images  []struct{ ID string }
			Volumes []struct{ Name string }
		}
		if err = json.Unmarshal([]byte(field(r, "summary_json")), &data); err != nil {
			return nil, err
		}
		if data.Engine != engine {
			continue
		}
		why := "应用备份 " + field(r, "name")
		for _, v := range data.Images {
			add("image", v.ID, why)
		}
		for _, v := range data.Volumes {
			add("volume", v.Name, why)
		}
	}
	recoveries, err := q.rows("select summary_json from container_recreations where engine_id=? and status in ('RUNNING','RESTORING','NEEDS_RECOVERY') limit 501", engine)
	if err != nil {
		return nil, err
	}
	if len(recoveries) > 500 {
		return nil, imageConflict("容器重建引用超过读取上限")
	}
	for _, row := range recoveries {
		r, err := parseObject(row["summary_json"])
		if err != nil {
			return nil, err
		}
		for _, k := range []string{"originalImage", "targetImage"} {
			add("image", field(r, k), "容器重建恢复点")
		}
	}
	pending, err := q.rows("select p.request_json from docker_app_transfers p join tasks t on t.id=p.task_id where p.engine_id=? and t.status in ('RUNNING','PENDING','CANCEL_REQUESTED','NEEDS_ATTENTION') limit 501", engine)
	if err != nil {
		return nil, err
	}
	if len(pending) > 500 {
		return nil, imageConflict("应用迁移引用超过读取上限")
	}
	for _, row := range pending {
		var req struct {
			Options struct {
				Volumes   []string
				VolumeMap map[string]string
			}
		}
		if err = json.Unmarshal([]byte(field(row, "request_json")), &req); err != nil {
			return nil, err
		}
		for _, v := range req.Options.Volumes {
			add("volume", v, "应用迁移任务")
		}
		for _, v := range req.Options.VolumeMap {
			add("volume", v, "应用迁移任务")
		}
	}
	return refs, nil
}

type fleetAsset struct {
	Kind       string   `json:"kind"`
	Name       string   `json:"name"`
	Engine     string   `json:"engine"`
	Identity   string   `json:"identity"`
	Refs       []string `json:"refs"`
	Bytes      *int64   `json:"bytes"`
	Releasable *int64   `json:"releasable"`
	Tags       []string `json:"tags"`
	Digests    []string `json:"digests,omitempty"`
	Observed   int64    `json:"observedAt"`
}

func (q *request) protectFleetImages(t sshTarget, engine string, removals []imageRemoval) error {
	images := make([]dockerinventory.Image, len(removals))
	for i, r := range removals {
		images[i] = dockerinventory.Image{ID: r.ID, EngineID: engine, Tags: r.Tags, Digests: r.Digests}
	}
	if err := q.linkImages(t.ID, t.Fingerprint, images); err != nil {
		return err
	}
	hidden, err := q.rows("select storage_key,image_digest,archive_image_id from artifacts where artifact_type='DOCKER_IMAGE' and storage_type='REMOTE_IMAGE' and server_id=? and pruned_at is null and lifecycle_state<>'DELETED'", t.ID)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	keys := map[string]bool{}
	for _, r := range hidden {
		ids[field(r, "image_digest")] = true
		ids[field(r, "archive_image_id")] = true
		keys[canonicalImage(field(r, "storage_key"))] = true
	}
	matches := func(tag string) bool { return keys[canonicalImage(tag)] }
	for i, v := range images {
		if len(v.Artifacts) > 0 || ids[v.ID] || slices.ContainsFunc(v.Tags, matches) || slices.ContainsFunc(v.Digests, matches) {
			removals[i].Reasons = append(removals[i].Reasons, "历史产物或保留策略")
		}
	}
	return nil
}

func (q *request) fleetInventory(ctx context.Context, c *client.Client, engine string, t sshTarget) ([]fleetAsset, error) {
	images, err := c.ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		return nil, err
	}
	users, err := c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, err
	}
	volumes, err := c.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, err
	}
	if len(volumes.Warnings) > 0 || len(volumes.Items) > 2000 || len(images.Items) > 2000 || len(users.Items) > 3000 {
		return nil, imageConflict("单机清单不完整或超过核查上限")
	}
	usage, err := c.DiskUsage(ctx, client.DiskUsageOptions{Images: true, Volumes: true, Verbose: true})
	if err != nil {
		return nil, err
	}
	refs, err := q.fleetReferences(engine)
	if err != nil {
		return nil, err
	}
	out := make([]fleetAsset, 0, len(volumes.Items)+len(images.Items))
	at := now()
	appendAsset := func(v fleetAsset) {
		v.Engine = engine
		v.Observed = at
		key := v.Kind + ":" + v.Name
		v.Refs = distinct(append(v.Refs, refs[key]...))
		if len(v.Refs) > 0 {
			v.Releasable = nil
		}
		out = append(out, v)
	}
	selected := make([]imageSelection, len(images.Items))
	for i, v := range images.Items {
		if !dockerinventory.ImageID.MatchString(v.ID) {
			return nil, imageConflict("镜像身份不可读")
		}
		selected[i] = imageSelection{server: t.ID, id: v.ID}
	}
	removals := assessImages(engine, selected, images, users, usage)
	if err = q.protectFleetImages(t, engine, removals); err != nil {
		return nil, err
	}
	shared := map[string]int64{}
	for _, im := range usage.Images.Items {
		shared[im.ID] = im.SharedSize
	}
	for i, r := range removals {
		v := fleetAsset{Kind: "image", Name: r.ID, Identity: r.Identity, Tags: r.Tags, Digests: r.Digests, Refs: r.Reasons}
		if n := images.Items[i].Size; n >= 0 {
			v.Bytes = &n
			if size, ok := shared[r.ID]; ok && size >= 0 {
				free := max(0, n-size)
				v.Releasable = &free
			}
		}
		appendAsset(v)
	}
	unknown := false
	for _, u := range users.Items {
		if u.Mounts == nil {
			unknown = true
		}
		for _, m := range u.Mounts {
			if m.Type != "volume" {
				continue
			}
			if m.Name == "" {
				unknown = true
				continue
			}
			name := u.ID
			if len(u.Names) > 0 {
				name = strings.TrimPrefix(u.Names[0], "/")
			}
			key := "volume:" + m.Name
			refs[key] = append(refs[key], "容器 "+name+" ("+string(u.State)+")")
		}
	}
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || info.Info.ID != engine {
		return nil, imageConflict("无法确认引擎身份")
	}
	clock, _ := time.Parse(time.RFC3339Nano, info.Info.SystemTime)
	sizes := map[string]int64{}
	for _, v := range usage.Volumes.Items {
		if u := v.UsageData; u != nil {
			if u.RefCount != 0 {
				refs["volume:"+v.Name] = append(refs["volume:"+v.Name], "引擎报告引用或引用数未知")
			}
			sizes[v.Name] = u.Size
		}
	}
	for _, vol := range volumes.Items {
		if len(vol.Name) > 126 || !imageVolumeName.MatchString(vol.Name) {
			continue
		}
		v := fleetAsset{Kind: "volume", Name: vol.Name, Tags: []string{}, Identity: selectionHash([]any{engine, vol.Name, vol.CreatedAt, vol.Driver, vol.Scope, vol.Options, vol.Labels})}
		if unknown {
			v.Refs = append(v.Refs, "部分容器挂载未知")
		}
		created, err := time.Parse(time.RFC3339Nano, vol.CreatedAt)
		if err != nil || clock.Sub(created) < 3*time.Second || vol.Driver != "local" || vol.Scope != "local" || len(vol.Options) > 0 {
			v.Refs = append(v.Refs, "卷身份、年龄或驱动无法确认")
		}
		if len(vol.Labels) > 0 {
			v.Refs = append(v.Refs, "卷标签或所有者保护")
		}
		if n, ok := sizes[vol.Name]; !ok {
			v.Refs = append(v.Refs, "无法确认卷引用计数")
		} else if n >= 0 {
			v.Bytes = &n
			v.Releasable = &n
		}
		appendAsset(v)
	}
	return out, nil
}
