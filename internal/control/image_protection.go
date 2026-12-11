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

// Include local historical and temporary artifacts even when they are hidden in the UI.
func (q *request) imageWritable(server, tag string, im client.ImageInspectResult) error {
	rows, err := q.rows("select storage_key,image_digest,archive_image_id,physical_json from artifacts where artifact_type='DOCKER_IMAGE' and storage_type='REMOTE_IMAGE' and server_id=? and pruned_at is null and lifecycle_state<>'DELETED'", server)
	if err != nil {
		return err
	}
	match := func(tags []string, ref string) bool {
		return slices.ContainsFunc(tags, func(t string) bool { return canonicalImage(t) == canonicalImage(ref) })
	}
	for _, row := range rows {
		ref := field(row, "storage_key")
		if tag != "" && canonicalImage(tag) == canonicalImage(ref) || im.ID != "" && (row["image_digest"] == im.ID || row["archive_image_id"] == im.ID || match(im.RepoTags, ref) || match(im.RepoDigests, ref)) {
			return imageConflict("镜像或标签受已登记产物保护")
		}
	}
	if im.ID != "" {
		images := []dockerinventory.Image{{ID: im.ID, Tags: im.RepoTags, Digests: im.RepoDigests}}
		if err = q.linkImages(server, "", images); err != nil {
			return err
		}
		if len(images[0].Artifacts) > 0 {
			return imageConflict("镜像或标签关联已登记产物")
		}
	}
	return nil
}

func (q *request) platformImageRefs(engine, id string) error {
	var pinned bool
	if err := q.row("select exists(select 1 from docker_fleet_pins where engine_id=? and kind='image' and name=?)", engine, id).Scan(&pinned); err != nil {
		return err
	}
	if pinned {
		return imageConflict("镜像已被人工保护")
	}
	packages, err := q.rows("select summary_json from docker_app_packages limit 2001")
	if err != nil {
		return err
	}
	if len(packages) > 2000 {
		return imageConflict("应用包引用超过读取上限")
	}
	for _, row := range packages {
		var p struct {
			Engine string
			Images []struct{ ID string }
		}
		if err = json.Unmarshal([]byte(field(row, "summary_json")), &p); err != nil {
			return err
		}
		if p.Engine == engine && slices.ContainsFunc(p.Images, func(i struct{ ID string }) bool { return i.ID == id }) {
			return imageConflict("镜像仍被应用备份引用")
		}
	}
	rows, err := q.rows("select summary_json from container_recreations where engine_id=? and status in ('RUNNING','RESTORING','NEEDS_RECOVERY') limit 501", engine)
	if err != nil {
		return err
	}
	if len(rows) > 500 {
		return imageConflict("容器重建引用超过读取上限")
	}
	for _, row := range rows {
		v, err := parseObject(row["summary_json"])
		if err != nil {
			return err
		}
		if v["originalImage"] == id || v["targetImage"] == id {
			return imageConflict("镜像仍被容器重建恢复点引用")
		}
	}
	return nil
}

func (q *request) deleteReviewedImage(parent context.Context, c *client.Client, m imageAction, server string, evidence map[string]string) error {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	if !dockerinventory.ImageID.MatchString(m.ImageID) || !targetDigest.MatchString(m.DeletionIdentity) {
		return imageConflict("缺少镜像删除预览")
	}
	engine := m.EngineIDs[server]
	images, err := c.ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		return err
	}
	users, err := c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return err
	}
	if len(images.Items) > 2000 || len(users.Items) > 3000 {
		return imageConflict("单机引用超过核查上限")
	}
	for _, u := range users.Items {
		if !dockerinventory.ImageID.MatchString(u.ImageID) || u.ImageID == m.ImageID {
			return imageConflict("仍有容器引用镜像或容器镜像身份未知")
		}
	}
	usage, err := c.DiskUsage(ctx, client.DiskUsageOptions{Images: true, Verbose: true})
	if err != nil {
		return err
	}
	for _, im := range usage.Images.Items {
		if im.ID == m.ImageID && im.Containers > 0 {
			return imageConflict("引擎报告仍有容器引用镜像")
		}
	}
	found := false
	for _, im := range images.Items {
		if im.ParentID == m.ImageID {
			return imageConflict("其他镜像依赖此父镜像")
		}
		if im.ID != m.ImageID {
			continue
		}
		tags := slices.DeleteFunc(append([]string{}, im.RepoTags...), func(t string) bool { return t == "<none>:<none>" })
		digests := append([]string{}, im.RepoDigests...)
		slices.Sort(tags)
		slices.Sort(digests)
		if selectionHash([]any{engine, im.ID, tags, digests, im.Created}) != m.DeletionIdentity || len(tags) > 1 || len(digests) > 1 {
			return imageConflict("删除预览后的标签、摘要或镜像引用已变化")
		}
		for k := range im.Labels {
			if strings.HasPrefix(k, "io.veyops.") || k == "com.docker.swarm.service.id" {
				return imageConflict("管理标签保护此镜像")
			}
		}
		found = true
	}
	if !found {
		return imageConflict("预览的镜像已不存在")
	}
	tx, err := q.api.Database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	locked := *q
	locked.tx = tx
	// Block new platform references until the non-forced removal completes.
	if q.api.Database.Dialect == "postgres" {
		_, err = locked.exec("lock table artifacts, projects, docker_fleet_pins, docker_app_packages, container_recreations in share mode")
	} else {
		_, err = locked.exec("update servers set id=id where id=?", server)
	}
	if err != nil {
		return err
	}
	im, err := c.ImageInspect(ctx, m.Reference)
	if err != nil || im.ID != m.ImageID {
		return imageConflict("所选引用已改指其他镜像")
	}
	if err = locked.imageWritable(server, m.Reference, im); err != nil {
		return err
	}
	if err = locked.platformImageRefs(engine, im.ID); err != nil {
		return err
	}
	actual, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || actual.Info.ID != engine {
		return imageConflict("执行前引擎身份已变化")
	}
	_, opErr := c.ImageRemove(ctx, im.ID, client.ImageRemoveOptions{Force: false, PruneChildren: false})
	left, err := inspectOptional(ctx, c, im.ID)
	if err != nil {
		return uncertainImage("删除回执不完整，请核对原镜像 ID")
	}
	if left.ID != "" {
		if opErr != nil {
			return imageConflict("引擎拒绝删除，镜像仍存在，请核对新增引用")
		}
		return uncertainImage("原镜像仍存在")
	}
	evidence["imageId"] = im.ID
	evidence["state"] = "absent"
	return tx.Commit()
}
