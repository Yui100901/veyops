package control

import (
	"context"
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Yui100901/veyops/internal/buildargs"
	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/imagebuild"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

type rebuildOptions struct {
	ArtifactID, ServerID, ImageID, DefinitionID, Mode, WorkspaceID, RepositoryID, Revision, RevisionType, ContextPath, Dockerfile string
	BuildArgs                                                                                                                     []buildargs.Pin
}

type rebuildPlan struct {
	resolvedRef       object
	RunID             string             `json:"runId"`
	ProjectID         string             `json:"projectId"`
	ServiceID         string             `json:"serviceId"`
	ArtifactID        string             `json:"artifactId,omitempty"`
	DefinitionID      string             `json:"definitionId,omitempty"`
	OldImageID        string             `json:"oldImageId,omitempty"`
	OldReference      string             `json:"oldReference,omitempty"`
	OldDigest         string             `json:"oldDigest,omitempty"`
	Name              string             `json:"name,omitempty"`
	ServerID          string             `json:"serverId,omitempty"`
	EngineID          string             `json:"engineId"`
	Platform          string             `json:"platform"`
	Mode              string             `json:"mode"`
	Recipe            rebuildRecipe      `json:"recipe"`
	BuildArgsRecorded bool               `json:"buildArgsRecorded"`
	BuildArgChanges   []buildargs.Change `json:"buildArgChanges"`
	Reference         string             `json:"reference"`
	Binding           string             `json:"sourceBinding"`
	imagebuild.ContextReceipt
}

func (q *request) rebuildInput() (rebuildOptions, error) {
	var v rebuildOptions
	b, err := q.body("artifactId", "serverId", "imageId", "definitionId", "mode", "workspaceId", "repositoryId", "revision", "revisionType", "contextPath", "dockerfile", "buildArgs")
	if err != nil {
		return v, err
	}
	bad := reject(400, "请核对镜像来源、构建路径与参数")
	if json.Unmarshal([]byte(encode(b)), &v) != nil {
		return v, bad
	}
	for _, id := range []string{v.ArtifactID, v.ServerID, v.DefinitionID, v.WorkspaceID, v.RepositoryID} {
		if id != "" && !catalogRunID.MatchString(id) {
			return v, bad
		}
	}
	if args, ok := b["buildArgs"]; ok {
		if v.BuildArgs == nil || len(v.BuildArgs) > 32 {
			return v, bad
		}
		for i, arg := range v.BuildArgs {
			raw := obj(items(args)[i])
			if len(raw) != 3 || raw["name"] != arg.Name || raw["key"] != arg.Key || raw["environmentSetId"] != arg.Set || uuid.Validate(arg.Set) != nil {
				return v, bad
			}
		}
	}
	if !slices.Contains([]string{"", "WORKSPACE", "GIT"}, v.Mode) || !slices.Contains([]string{"", "COMMIT", "BRANCH", "TAG"}, v.RevisionType) || len(v.Revision) > 255 {
		return v, bad
	}
	if v.ArtifactID != "" {
		if v.ServerID != "" || v.ImageID != "" {
			return v, bad
		}
	} else if v.ServerID == "" || !catalogDigest.MatchString(v.ImageID) || v.DefinitionID == "" {
		return v, reject(400, "请选择历史镜像产物或服务器、镜像 ID 和项目产物定义")
	}
	return v, nil
}

func rebuildPath(name string) bool {
	if !fs.ValidPath(name) || len(name) > 300 || strings.ContainsAny(name, "\\:") || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.EqualFold(part, ".git") || strings.EqualFold(part, ".veyops") {
			return false
		}
	}
	return true
}

func (q *request) rebuildOriginal(project, id string) (object, error) {
	if id == "" {
		return nil, nil
	}
	rows, err := q.rows(`select storage_key,storage_type,server_id,service_id,artifact_definition_id,artifact_name,built_image_id,built_image_platform,
 archive_image_id,image_digest,physical_json,image_build_recipe,compose_checksum from artifacts where project_id=? and id=? and artifact_type='DOCKER_IMAGE'`, project, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, reject(404, "此项目中没有该镜像产物实例")
	}
	return rows[0], nil
}

func (p *rebuildPlan) original(v rebuildOptions, row object) (rebuildRecipe, string, error) {
	var prev rebuildRecipe
	p.ArtifactID = v.ArtifactID
	p.ServerID = v.ServerID
	p.DefinitionID = v.DefinitionID
	p.OldImageID = v.ImageID
	p.ServiceID = field(row, "service_id")
	p.Name = field(row, "artifact_name")
	p.OldReference = field(row, "storage_key")
	fingerprint := ""
	if row != nil {
		if raw := field(row, "image_build_recipe"); raw != "" {
			if json.Unmarshal([]byte(raw), &prev) != nil {
				return prev, "", reject(409, "构建配方不可读")
			}
		}
		physical, err := parseObject(row["physical_json"])
		if err != nil {
			return prev, "", err
		}
		p.ServerID = field(row, "server_id")
		if id := field(row, "artifact_definition_id"); id != "" {
			p.DefinitionID = id
		}
		for _, id := range []string{field(row, "built_image_id"), field(physical, "imageId"), field(row, "archive_image_id")} {
			if id != "" {
				p.OldImageID = id
				break
			}
		}
		p.OldDigest = field(obj(physical["publishedImage"]), "digest")
		if row["storage_type"] == "REGISTRY_IMAGE" {
			p.OldDigest = field(row, "image_digest")
		} else if p.OldImageID == "" {
			p.OldImageID = field(row, "image_digest")
		}
		p.Platform = field(row, "built_image_platform")
		if p.Platform == "" {
			p.Platform = field(physical, "platform")
		}
		p.EngineID = field(physical, "engineId")
		fingerprint = field(physical, "hostKeyFingerprint")
		if physical["builderId"] == "manager-webhook" {
			prev.Isolated = true
		}
	}
	p.Recipe = rebuildRecipe{Dockerfile: "Dockerfile", ContextPath: ".", RegistryID: prev.RegistryID, Isolated: prev.Isolated}
	for _, s := range []string{prev.ContextPath, v.ContextPath} {
		if s != "" {
			p.Recipe.ContextPath = s
		}
	}
	for _, s := range []string{prev.Dockerfile, v.Dockerfile} {
		if s != "" {
			p.Recipe.Dockerfile = s
		}
	}
	if !rebuildPath(p.Recipe.ContextPath) || !rebuildPath(p.Recipe.Dockerfile) || p.Recipe.Dockerfile == "." {
		return prev, "", reject(400, "构建目录和 Dockerfile 必须使用安全的相对路径")
	}
	p.Mode = v.Mode
	if p.Mode == "" {
		p.Mode = "GIT"
		if v.WorkspaceID != "" || prev.WorkspaceArtifactID != "" {
			p.Mode = "WORKSPACE"
		}
	}
	return prev, fingerprint, nil
}

func (p *rebuildPlan) arguments(q *request, prev rebuildRecipe, requested []buildargs.Pin) error {
	var before []buildargs.Pin
	if prev.BuildArgs != nil {
		before = *prev.BuildArgs
		p.BuildArgsRecorded = true
	}
	if requested == nil {
		requested = before
	}
	result, err := buildargs.Resolve(q.Context(), q.api.Database, buildargs.Request{ProjectID: p.ProjectID, Previous: before, Refs: requested})
	if err != nil {
		return err
	}
	if result.Error != "" {
		return reject(result.Status, result.Error)
	}
	p.BuildArgChanges = result.Changes
	p.Recipe.BuildArgs = &result.Pins
	return nil
}

func (p *rebuildPlan) response(expires int64) object {
	return object{"id": p.RunID, "runId": p.RunID, "expiresAt": expires, "artifactId": p.ArtifactID, "oldImageId": p.OldImageID, "oldReference": p.OldReference, "oldDigest": p.OldDigest, "serverId": p.ServerID, "engineId": p.EngineID, "platform": p.Platform, "mode": p.Mode, "reference": p.Reference, "sources": p.Recipe.Sources, "context": p.Recipe.ContextPath, "dockerfile": p.Recipe.Dockerfile, "buildArgs": p.Recipe.BuildArgs, "buildArgChanges": p.BuildArgChanges, "buildArgsRecorded": p.BuildArgsRecorded, "contextSha": p.SHA256, "bytes": p.Bytes, "workspaceId": p.Recipe.WorkspaceArtifactID}
}

func (q *request) previewRebuild() (any, error) {
	project, err := resourceParam(q, "project")
	if err != nil {
		return nil, err
	}
	if err = q.project(project); err != nil {
		return nil, err
	}
	options, err := q.rebuildInput()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(q.Context(), 4*time.Minute)
	defer cancel()
	select {
	case q.api.archiveSlots <- struct{}{}:
		defer func() { <-q.api.archiveSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	probe := *q
	probe.Request = q.Request.WithContext(ctx)
	row, err := probe.rebuildOriginal(project, options.ArtifactID)
	if err != nil {
		return nil, err
	}
	p := rebuildPlan{RunID: uuid.NewString(), ProjectID: project}
	prev, fp, err := p.original(options, row)
	if err != nil {
		return nil, err
	}
	if p.ServiceID == "" {
		p.ServiceID = deliveryexec.GraphScopeID("unscoped-artifacts", project)
	}
	if err = p.arguments(&probe, prev, options.BuildArgs); err != nil {
		return nil, err
	}
	if err = p.selectSources(&probe, options, prev); err != nil {
		return nil, err
	}
	commit := strings.Repeat("0", 40)
	if len(p.Recipe.Sources) > 0 {
		commit = p.Recipe.Sources[0].CommitSHA
	}
	p.Reference = "veyops-build/" + project + ":" + commit + "-" + p.RunID
	env, err := p.resolve(&probe)
	if err != nil {
		return nil, err
	}
	if selectionHash(row) != selectionHash(env.origin) {
		return nil, reject(409, "原镜像产物已变化，请重新预览")
	}
	if p.EngineID != "" && p.ServerID != "" && fp != env.host.Fingerprint {
		return nil, reject(409, "原构建服务器的指纹已变化")
	}
	p.Binding = env.key
	p.Recipe.CredentialRefs = env.credentials
	if p.DefinitionID != "" {
		p.Name = field(env.definition, "slug")
	}
	if err = env.engine(&probe, true, func(c *client.Client) error { return p.inspect(&probe, c, env, true) }); err != nil {
		return nil, err
	}
	prepared, err := p.prepare(&probe, env)
	if err != nil {
		return nil, err
	}
	p.ContextReceipt = prepared.receipt
	prepared.close()
	if prev.Digest != "" && unchangedSources(prev, p.Recipe) && prev.Digest != p.Source {
		return nil, reject(409, "当前构建文件与历史来源不同，请选择对应的完整工作区")
	}
	p.Recipe.Digest = p.Source
	return q.write(operator, false, func(w *request) (any, error) {
		if err := w.graphLock(); err != nil {
			return nil, err
		}
		if _, err = p.resolve(w); err != nil {
			return nil, err
		}
		var pins []any
		if err = json.Unmarshal([]byte(encode(p.Recipe.BuildArgs)), &pins); err != nil {
			return nil, err
		}
		if err = w.checkRebuildPins(project, pins); err != nil {
			return nil, err
		}
		at := now()
		if _, err = w.exec("delete from image_rebuild_previews where expires_at<?", at); err != nil {
			return nil, err
		}
		expires := at + 600000
		if _, err = w.exec("insert into image_rebuild_previews(id,project_id,user_id,expires_at,plan_json) values(?,?,?,?,?)", p.RunID, project, w.user.ID, expires, encode(p)); err != nil {
			return nil, err
		}
		return p.response(expires), nil
	})
}
