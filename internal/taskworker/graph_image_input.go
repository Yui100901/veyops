package taskworker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/registryapi"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

var graphImageReference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,511}$`)
var graphEngine = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,180}$`)

func (d GraphPath) ValidInput() bool {
	if d.Kind == "DOCKER_IMAGE" {
		return validPathID(d.ID) && registryapi.ValidImageRepository(d.Name) && d.RelativePath == "."
	}
	return d.Valid()
}

// Historical image inputs, like paths, are admitted only when a unique
// instance is bound to the target. Do not substitute a similarly named tag,
// another machine, or an unconfirmed registry pull.
func ResolveGraphInput(ctx context.Context, tx *sql.Tx, vault *secrets.Vault, project string, d GraphPath, id string) (string, GraphPhysical, string, error) {
	if d.Kind != "DOCKER_IMAGE" {
		return ResolveGraphPath(ctx, tx, vault, project, d, id)
	}
	var p GraphPhysical
	if tx == nil || vault == nil || !validPathID(id) || !d.ValidInput() {
		return "", p, "", errGraphPath
	}
	rows, err := tx.QueryContext(ctx, `select id,server_id,storage_key,physical_json from artifacts
	where project_id=$1 and artifact_definition_id=$2 and (id=$3 or logical_artifact_id=$3)
	and lifecycle_state='ACTIVE' and pruned_at is null and temporary_root_id is null and archive_deleted_at is null
	and storage_type='REMOTE_IMAGE' and artifact_type='DOCKER_IMAGE' and artifact_kind='DOCKER_IMAGE' and physical_json is not null order by id limit 2`, project, d.ID, id)
	if err != nil {
		return "", p, "", err
	}
	defer rows.Close()
	var instance, server, key, raw string
	if !rows.Next() {
		return "", p, "", errGraphPath
	}
	if err = rows.Scan(&instance, &server, &key, &raw); err != nil {
		return "", p, "", err
	}
	if rows.Next() || rows.Err() != nil || !validPathID(instance) || json.Unmarshal([]byte(raw), &p) != nil ||
		p.Kind != d.Kind || p.Location != "DOCKER_ENGINE" || p.ServerID == "" || p.ServerID != server || p.HostKey == "" ||
		p.ImageReference != key || !graphImageReference.MatchString(key) || !graphEngine.MatchString(p.EngineID) ||
		!dockerinventory.ImageID.MatchString(p.ImageID) || !graphImagePlatform.MatchString(p.Platform) {
		return "", p, "", errGraphPath
	}
	hash := sha256.Sum256([]byte(raw))
	return instance, p, hex.EncodeToString(hash[:]), nil
}

func (i GraphInput) imageRef(run string) string {
	if i.Source != "CURRENT" {
		return i.ImageReference
	}
	if i.BuildNodeID != "" {
		return (GraphBuild{NodeID: i.BuildNodeID}).reference(run)
	}
	return (GraphImage{Name: i.Slug}).Reference(run)
}

type graphImageSource struct {
	GraphPhysical
	source Target
	pull   *GraphRegistry
}

func (h *Host) verifyGraphImageInputs(ctx context.Context, j *Job, t Target, images []graphImageSource, check func(context.Context) error) Result {
	mutated := false
	err := h.withGraphDocker(ctx, j, t, func(ctx context.Context, c *client.Client, guard func() error) error {
		engine, err := graphEngineID(ctx, c)
		if err != nil {
			return err
		}
		v, err := c.ServerVersion(ctx, client.ServerVersionOptions{})
		if err != nil || v.Os == "" || v.Arch == "" {
			return errGraphPath
		}
		variant := ""
		if v.Arch == "arm" {
			info, err := c.Info(ctx, client.InfoOptions{})
			if err != nil || info.Info.ID != engine {
				return errGraphPath
			}
			if m := regexp.MustCompile(`^armv([5-8])`).FindStringSubmatch(info.Info.Architecture); m != nil {
				variant = "v" + m[1]
			}
		}
		for _, p := range images {
			target := strings.Split(p.Platform, "/")
			if p.ServerID == t.ID && p.EngineID != engine || len(target) < 2 || target[0] != v.Os || target[1] != v.Arch ||
				len(target) == 3 && !dockerinventory.SupportsVariant(v.Arch, target[2], variant) {
				return errGraphPath
			}
			id, platform, err := graphImageInfo(ctx, c, p.ImageReference)
			if errdefs.IsNotFound(err) && (p.ServerID != t.ID || p.pull != nil) {
				recheck := func(ctx context.Context) error {
					if err := guard(); err != nil {
						return err
					}
					if err := check(ctx); err != nil {
						return err
					}
					if current, err := graphEngineID(ctx, c); err != nil || current != engine {
						return errGraphPath
					}
					return nil
				}
				if err := h.relayGraphImage(ctx, j, t, c, p, recheck, &mutated); err != nil {
					return err
				}
				id, platform, err = graphImageInfo(ctx, c, p.ImageReference)
			}
			if err != nil || id != p.ImageID || platform != p.Platform {
				return errGraphPath
			}
		}
		if current, err := graphEngineID(ctx, c); err != nil || current != engine {
			return errGraphPath
		}
		return guard()
	})
	if err != nil {
		if mutated {
			return uncertain("镜像导入或标签未获确认，请核查目标机")
		}
		return failed("", "镜像标签、ID、平台或引擎与已确认版本不符")
	}
	return success()
}
