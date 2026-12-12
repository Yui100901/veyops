package control

import (
	"context"
	"slices"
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
	refs, err := q.fleetReferences(engine)
	if err != nil {
		return err
	}
	if reasons := refs["image:"+id]; len(reasons) > 0 {
		return imageConflict(reasons[0])
	}
	return nil
}

func (q *request) deleteReviewedImage(parent context.Context, c *client.Client, m imageAction, server string, evidence map[string]string, verify func(*request) error) error {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	if !dockerinventory.ImageID.MatchString(m.ImageID) || !targetDigest.MatchString(m.DeletionIdentity) {
		return imageConflict("缺少镜像删除预览")
	}
	engine := m.EngineIDs[server]
	review, err := imageRemovalInventory(ctx, c, engine, []imageSelection{{server: server, id: m.ImageID, ref: m.Reference}})
	if err != nil {
		return err
	}
	if len(review[0].Reasons) > 0 {
		return imageConflict(review[0].Reasons[0])
	}
	if review[0].Identity != m.DeletionIdentity {
		return imageConflict("删除预览后的标签、摘要或镜像引用已变化")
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
	if err = verify(&locked); err != nil {
		return err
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
