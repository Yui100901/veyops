package taskworker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

// Compare the BUILD receipt with the temporary tag and the Engine before
// publishing the per-run alias. Workspace aliases must already exist. Never
// intentionally replace a tag owned by another image.
func (h *Host) captureGraphImages(ctx context.Context, j *Job, t Target) ([]GraphBuildReceipt, error) {
	g := j.graph
	if len(g.Images) == 0 {
		return nil, nil
	}
	receipts := make([]GraphBuildReceipt, len(g.Images))
	if err := h.queue.change(ctx, j, false, func(tx *sql.Tx, _ string) error {
		if err := g.checkDocker(ctx, tx, j, t); err != nil {
			return err
		}
		for i, d := range g.Images {
			if d.Source == "BUILT_IN" {
				r, err := readGraphBuild(ctx, tx, g.RunID, d.BuildNodeID)
				if err != nil {
					return err
				}
				receipts[i] = r
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	err := h.withGraphDocker(ctx, j, t, func(ctx context.Context, c *client.Client, guard func() error) error {
		engine, err := graphEngineID(ctx, c)
		if err != nil {
			return err
		}
		for i, d := range g.Images {
			r := &receipts[i]
			ref := d.Reference(g.RunID)
			if d.Source == "BUILT_IN" {
				id, platform, err := graphImageInfo(ctx, c, r.BuildInputs.reference(g.RunID))
				if err != nil || id != r.ImageID || platform != r.Platform || r.EngineID != engine {
					return errGraphPath
				}
				current, _, err := graphImageInfo(ctx, c, ref)
				if errdefs.IsNotFound(err) {
					if err := guard(); err != nil {
						return err
					}
					if eg, err := graphEngineID(ctx, c); err != nil || eg != engine {
						return errGraphPath
					}
					if _, err := c.ImageTag(ctx, client.ImageTagOptions{Source: r.ImageID, Target: ref}); err != nil {
						return err
					}
				} else if err != nil || current != r.ImageID {
					return errGraphPath
				}
			}
		}
		for i, d := range g.Images {
			r := &receipts[i]
			id, platform, err := graphImageInfo(ctx, c, d.Reference(g.RunID))
			if err != nil || d.Source == "BUILT_IN" && (r.ImageID != id || r.Platform != platform) {
				return errGraphPath
			}
			r.EngineID, r.ImageID, r.Platform = engine, id, platform
			if d.Push != nil {
				if err := h.pushGraphImage(ctx, j, t, c, d, r); err != nil {
					return err
				}
			}
		}
		if eg, err := graphEngineID(ctx, c); err != nil || eg != engine {
			return errGraphPath
		}
		return nil
	})
	return receipts, err
}

func commitGraphImages(ctx context.Context, tx *sql.Tx, project string, t Target, g *GraphCommand, now int64, receipts []GraphBuildReceipt) error {
	if len(receipts) != len(g.Images) {
		return errGraphPath
	}
	if len(g.Images) == 0 {
		return nil
	}
	sources, err := graphPathSources(ctx, tx, g.RunID)
	if err != nil {
		return err
	}
	var commit any
	if len(sources) > 0 {
		commit = sources[0].CommitSHA
	}
	provenance := make([]map[string]string, 0, len(sources))
	for _, s := range sources {
		provenance = append(provenance, map[string]string{"repositoryId": s.RepositoryID, "commitSha": s.CommitSHA, "ref": s.Ref, "path": s.Directory})
	}
	for i, d := range g.Images {
		r := receipts[i]
		var registryID, recipe any
		if d.Source == "BUILT_IN" {
			original, err := readGraphBuild(ctx, tx, g.RunID, d.BuildNodeID)
			if err != nil || original.ImageID != r.ImageID || original.EngineID != r.EngineID || original.Platform != r.Platform ||
				original.BuildInputs.Digest != r.BuildInputs.Digest || original.BuildInputs.GraphBuild != r.BuildInputs.GraphBuild {
				return errGraphPath
			}
			data, _ := json.Marshal(map[string]any{"sources": provenance, "contextPath": r.BuildInputs.ContextPath, "dockerfile": r.BuildInputs.Dockerfile,
				"digest": r.BuildInputs.Digest, "buildArgs": []string{}, "isolated": false})
			recipe = string(data)
		}
		ref := d.Reference(g.RunID)
		physicalData := map[string]any{"kind": "DOCKER_IMAGE", "location": "DOCKER_ENGINE", "owner": "EXTERNAL", "engineId": r.EngineID,
			"imageId": r.ImageID, "imageReference": ref, "platform": r.Platform, "serverId": t.ID, "hostKeyFingerprint": t.HostKeyFingerprint}
		if d.Push != nil {
			if r.Published == nil || r.Published.RegistryID != d.Push.RegistryID || r.Published.RegistryURL != d.Push.RegistryURL {
				return errGraphPath
			}
			physicalData["publishedImage"] = r.Published
			registryID = r.Published.RegistryID
		}
		physical, _ := json.Marshal(physicalData)
		location, _ := json.Marshal([]any{"DOCKER_ENGINE", []any{t.ID, []any{r.EngineID, r.ImageID}}})
		physicalKey := fmt.Sprintf("%x", sha256.Sum256(location))
		logical, instance := graphArtifactIdentity(project, g.RunID, d.ID, t.ID)
		err := one(tx.ExecContext(ctx, `insert into artifacts(id,logical_artifact_id,project_id,service_id,artifact_definition_id,artifact_type,artifact_name,
		 artifact_kind,storage_type,storage_key,server_id,graph_run_id,graph_node_run_id,physical_json,physical_key,
		 verification_status,verified_at,created_at,source_manifest,source_commit,built_image_id,built_image_platform,image_build_recipe,registry_id,image_repository,image_tag,image_digest)
		 select $1,$2,$3,$4,$5,'DOCKER_IMAGE',$6,'DOCKER_IMAGE','REMOTE_IMAGE',$7,$8,$9,$10,$11,$12,'AVAILABLE',$13,$13,1,$14,$15,$16,$17,$18,$6,$19,$15
		 where not exists(select 1 from artifacts where physical_key=$12 and lifecycle_state='CLEANING')`,
			instance, logical, project, graphScopedService(project, g.ServiceID), d.ID, d.Name, ref, t.ID, g.RunID, g.NodeRowID, string(physical), physicalKey, now, commit, r.ImageID, r.Platform, recipe, registryID, "run-"+g.RunID))
		if err != nil {
			return err
		}
		for position, s := range sources {
			if _, err = tx.ExecContext(ctx, `insert into artifact_sources(artifact_id,position,repository_id,commit_sha,git_ref,path)
			values($1,$2,$3,$4,nullif($5,''),nullif($6,''))`, instance, position, s.RepositoryID, s.CommitSHA, s.Ref, s.Directory); err != nil {
				return err
			}
		}
		details, _ := json.Marshal(map[string]any{"projectId": project, "artifactId": logical, "serverId": t.ID, "temporary": false})
		if _, err = tx.ExecContext(ctx, `insert into audit_logs(id,actor_type,action,resource_type,resource_id,details_json,created_at)
			values($1,'SYSTEM','artifact.register','artifact',$2,$3,$4)`, uuid.NewString(), instance, string(details), now); err != nil {
			return err
		}
	}
	return nil
}
