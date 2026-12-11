package control

import (
	"encoding/json"
	"net/url"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/go-chi/chi/v5"
)

// The public recipe carries input references and revisions. A private value
// added to a stored build snapshot must never become part of this response.
type rebuildArgPin struct {
	Name             string `json:"name"`
	EnvironmentSetID string `json:"environmentSetId"`
	Key              string `json:"key"`
	Revision         int64  `json:"revision"`
}

type rebuildSource struct {
	RepositoryID string `json:"repositoryId"`
	CommitSHA    string `json:"commitSha"`
	Path         string `json:"path,omitempty"`
	Ref          string `json:"ref,omitempty"`
	Subject      string `json:"subject,omitempty"`
	Workspace    *struct {
		RunID     string `json:"runId"`
		NodeRunID string `json:"nodeRunId"`
	} `json:"workspace,omitempty"`
}

type rebuildRecipe struct {
	Sources             []rebuildSource `json:"sources"`
	ContextPath         string          `json:"contextPath"`
	Dockerfile          string          `json:"dockerfile"`
	Digest              string          `json:"digest,omitempty"`
	RegistryID          string          `json:"registryId,omitempty"`
	Isolated            bool            `json:"isolated"`
	WorkspaceRunID      string          `json:"workspaceRunId,omitempty"`
	WorkspaceArtifactID string          `json:"workspaceArtifactId,omitempty"`
	CredentialRefs      []string        `json:"credentialRefs,omitempty"`
	// Absent pins are unknown; an empty list records a build using only Dockerfile defaults.
	BuildArgs *[]rebuildArgPin `json:"buildArgs,omitempty"`
}

const rebuildResultsSQL = `select id, pipeline_run_id as "runId", storage_key as reference,
	built_image_id as "imageId",source_commit as "commitSha",created_at as "createdAt"
	from artifacts where project_id=? and artifact_type='DOCKER_IMAGE' and `
const rebuildResultOrder = " order by created_at desc,id desc limit 50"

func (q *request) serverImageRebuilds() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	server, err := resourceParam(q, "server")
	if err != nil {
		return nil, err
	}
	image, err := url.PathUnescape(chi.URLParam(q.Request, "image"))
	if err != nil || !dockerinventory.ImageID.MatchString(image) {
		return nil, reject(400, "镜像 ID 无效")
	}
	if err := q.project(project); err != nil {
		return nil, err
	}
	return q.rows(rebuildResultsSQL+"rebuilt_from_server_id=? and rebuilt_from_image_id=?"+rebuildResultOrder, project, server, image)
}

func (q *request) imageRebuildOrigin() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	artifact, err := resourceParam(q, "artifact")
	if err != nil {
		return nil, err
	}
	if err := q.project(project); err != nil {
		return nil, err
	}
	rows, err := q.rows(`select storage_key,storage_type,server_id,pipeline_run_id,built_image_id,built_image_platform,
		archive_image_id,image_digest,physical_json,image_build_recipe,rebuilt_from_artifact_id,rebuilt_from_image_id,rebuilt_from_server_id
		from artifacts where project_id=? and id=? and artifact_type='DOCKER_IMAGE'`, project, artifact)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "此项目中没有该镜像产物实例")
	}
	row := rows[0]
	physical, err := parseObject(row["physical_json"])
	if err != nil {
		return nil, err
	}
	oldImageID := field(row, "built_image_id")
	if oldImageID == "" {
		oldImageID = field(physical, "imageId")
	}
	if oldImageID == "" {
		oldImageID = field(row, "archive_image_id")
	}
	registryDigest := field(obj(physical["publishedImage"]), "digest")
	if row["storage_type"] == "REGISTRY_IMAGE" {
		registryDigest = field(row, "image_digest")
	} else if oldImageID == "" {
		oldImageID = field(row, "image_digest")
	}
	platform := field(row, "built_image_platform")
	if platform == "" {
		platform = field(physical, "platform")
	}
	results, err := q.rows(rebuildResultsSQL+"rebuilt_from_artifact_id=?"+rebuildResultOrder, project, artifact)
	if err != nil {
		return nil, err
	}
	out := object{"artifactId": artifact, "reference": row["storage_key"], "serverId": row["server_id"], "runId": row["pipeline_run_id"],
		"oldImageId": oldImageID, "registryDigest": registryDigest, "repoDigests": physical["repoDigests"], "platform": platform,
		"parent": object{"artifactId": row["rebuilt_from_artifact_id"], "imageId": row["rebuilt_from_image_id"], "serverId": row["rebuilt_from_server_id"]}, "results": results}
	if raw := field(row, "image_build_recipe"); raw != "" {
		var recipe rebuildRecipe
		if err := json.Unmarshal([]byte(raw), &recipe); err != nil {
			return nil, err
		}
		if recipe.Sources == nil {
			recipe.Sources = []rebuildSource{}
		}
		out["recipe"] = recipe
	}
	return out, nil
}
