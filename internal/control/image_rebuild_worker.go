package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Yui100901/veyops/internal/archivefile"
	"github.com/Yui100901/veyops/internal/buildargs"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/imagebuild"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
)

func (q *request) authorizeRebuild(j *taskworker.Job, p *rebuildPlan) (rebuildEnvironment, error) {
	var who, raw string
	err := q.row(`select u.id,t.payload_json from tasks t join users u on u.id=t.created_by join pipeline_runs r on r.task_id=t.id
 where u.status='ACTIVE' and u.role in ('ADMIN','OPERATOR') and u.must_change_password=0
 and t.id=? and t.project_id=? and t.service_id=? and t.idempotency_key=? and t.task_type='IMAGE_REBUILD'
 and t.status='RUNNING' and t.deleted_at is null and t.lease_owner=? and t.attempt_count=? and t.lease_expires_at>?
 and r.id=? and r.project_id=t.project_id and r.service_id=t.service_id`, j.ID, p.ProjectID, p.ServiceID, "image-rebuild:"+p.RunID, j.Owner, j.Attempt, now(), p.RunID).Scan(&who, &raw)
	if err != nil || raw != string(j.Raw) {
		return rebuildEnvironment{}, errors.New("任务授权或快照已变化")
	}
	q.user.ID = who
	var pins []any
	if err = json.Unmarshal([]byte(encode(p.Recipe.BuildArgs)), &pins); err != nil {
		return rebuildEnvironment{}, err
	}
	if err = q.checkRebuildPins(p.ProjectID, pins); err != nil {
		return rebuildEnvironment{}, err
	}
	return p.resolve(q)
}

func (a *API) RebuildImage(ctx context.Context, j *taskworker.Job, guard func(context.Context) error) (taskworker.PublishRebuild, taskworker.Result) {
	failed := func(msg string) taskworker.Result { return taskworker.Result{Status: "FAILED", Message: msg} }
	var body struct {
		ImageRebuild rebuildPlan
		Targets      []sshTarget
	}
	if json.Unmarshal(j.Raw, &body) != nil {
		return nil, failed("镜像重建任务不可读")
	}
	p := body.ImageRebuild
	if p.Binding == "" || p.EngineID == "" || p.Recipe.BuildArgs == nil || p.SHA256 == "" || p.Recipe.Digest != p.Source || !rebuildPath(p.Recipe.ContextPath) || !rebuildPath(p.Recipe.Dockerfile) ||
		(p.ServerID == "" && len(body.Targets) != 0) || (p.ServerID != "" && (len(body.Targets) != 1 || body.Targets[0].ID != p.ServerID)) {
		return nil, failed("重建快照不完整，请重新预览")
	}
	select {
	case a.archiveSlots <- struct{}{}:
		defer func() { <-a.archiveSlots }()
	case <-ctx.Done():
		return nil, failed("等待重建资源时已停止")
	}
	q := a.recoveryRequest(ctx)
	e, err := q.authorizeRebuild(j, &p)
	if err != nil {
		return nil, failed("项目、构建来源或授权已变化，请重新预览")
	}
	if p.ServerID != "" && body.Targets[0] != e.host {
		return nil, failed("构建目标与预览不符")
	}
	prepared, err := p.prepare(q, e)
	if err != nil {
		return nil, failed("检出或工作区校验失败，请检查原始归档和构建文件")
	}
	defer prepared.close()
	if prepared.receipt != p.ContextReceipt {
		return nil, failed("重建上下文与预览不一致")
	}
	fence := func(c context.Context) error {
		if err := guard(c); err != nil {
			return err
		}
		_, err := a.recoveryRequest(c).authorizeRebuild(j, &p)
		return err
	}
	built := rebuildOutput{ID: uuid.NewString()}
	started := false
	err = e.engine(q, false, func(c *client.Client) error {
		if err := p.inspect(q, c, e, false); err != nil {
			return err
		}
		args, err := buildargs.Resolve(ctx, a.Database, buildargs.Request{ProjectID: p.ProjectID, Refs: *p.Recipe.BuildArgs, Materialize: true})
		if err != nil || args.Error != "" {
			return errors.New("构建参数已经变化")
		}
		options := imagebuild.Options{EngineID: p.EngineID, Reference: p.Reference, Dockerfile: p.Recipe.Dockerfile, BuildArgs: args.Values}
		if e.registry["credential_id"] != nil {
			user, pass, err := q.registryLogin(e.registry)
			if err != nil {
				return err
			}
			options.Registry = &imagebuild.Registry{Address: field(e.registry, "registry_url"), Username: user, Password: pass}
		}
		if err = fence(ctx); err != nil {
			return err
		}
		started = true
		id, err := imagebuild.Build(ctx, c, prepared.file, options)
		if err != nil {
			return err
		}
		if err = built.verify(ctx, c, p, e.host, id); err != nil {
			return err
		}
		if p.ServerID == "" {
			base := taskLogDir()
			if err = os.MkdirAll(filepath.Join(base, "artifacts"), 0700); err != nil {
				return err
			}
			root, err := archivefile.Directory(base, "artifacts")
			if err != nil {
				return err
			}
			defer root.Close()
			archive, err := imagearchive.ExportArtifact(ctx, c, root, p.RunID, p.EngineID, p.Reference, id, fence)
			if err != nil {
				return err
			}
			built.Archive = &archive
		}
		return fence(ctx)
	})
	if err != nil {
		if started {
			return nil, taskworker.Result{Status: "NEEDS_ATTENTION", Message: "构建已发出，结果未完成校验，请核查重建标签"}
		}
		return nil, failed("构建目标、参数或引擎已变化，请重新预览")
	}
	publish := func(c context.Context, tx *sql.Tx) (map[string]string, error) {
		w := a.recoveryRequest(c)
		w.tx = tx
		if _, err := w.authorizeRebuild(j, &p); err != nil {
			return nil, err
		}
		return built.save(w, j, p)
	}
	return publish, taskworker.Result{Status: "SUCCESS"}
}

type rebuildOutput struct {
	ID, ImageID, Platform, Key string
	Physical                   object
	Archive                    *imagearchive.Evidence
}

func (b *rebuildOutput) verify(ctx context.Context, c *client.Client, p rebuildPlan, host sshTarget, id string) error {
	bad := errors.New("重建镜像身份或架构与确认结果不符")
	info, err := c.Info(ctx, client.InfoOptions{})
	if err != nil || info.Info.ID != p.EngineID {
		return bad
	}
	im, err := c.ImageInspect(ctx, p.Reference)
	if err != nil || im.ID != id || !dockerinventory.ImageID.MatchString(id) {
		return bad
	}
	parts := strings.Split(p.Platform, "/")
	variant := ""
	if len(parts) == 3 {
		variant = parts[2]
	}
	if len(parts) < 2 || im.Os != parts[0] || im.Architecture != parts[1] || !supportsVariant(parts[1], im.Variant, variant) {
		return bad
	}
	b.ImageID = id
	b.Platform = strings.TrimSuffix(im.Os+"/"+im.Architecture+"/"+im.Variant, "/")
	physical := object{"kind": "DOCKER_IMAGE", "location": "DOCKER_ENGINE", "owner": "MANAGED", "engineId": p.EngineID, "imageId": id, "imageReference": p.Reference, "platform": b.Platform}
	location := host.ID
	if location != "" {
		physical["serverId"] = location
		physical["hostKeyFingerprint"] = host.Fingerprint
	} else {
		location = "manager"
		if p.Recipe.Isolated {
			location = "manager-webhook"
		}
		physical["builderId"] = location
	}
	if len(im.RepoDigests) > 0 {
		var digests []string
		for _, v := range im.RepoDigests {
			if _, sha, ok := strings.Cut(v, "@"); ok && dockerinventory.ImageID.MatchString(sha) {
				digests = append(digests, v)
			}
		}
		if len(digests) > 0 {
			physical["repoDigests"] = digests
		}
	}
	b.Key = selectionHash([]any{"DOCKER_ENGINE", []any{location, []any{p.EngineID, id}}})
	b.Physical = physical
	return nil
}

func (b *rebuildOutput) save(q *request, j *taskworker.Job, p rebuildPlan) (map[string]string, error) {
	storage := "REMOTE_IMAGE"
	var key, checksum, n, archiveID, platform, source any
	if a := b.Archive; a != nil {
		storage = "LOCAL_IMAGE"
		key, checksum, n, archiveID, platform = p.RunID+".tar.gz", a.Checksum, a.Bytes, b.ImageID, b.Platform
	}
	if len(p.Recipe.Sources) > 0 {
		source = p.Recipe.Sources[0].CommitSHA
	}
	var yaml, sum sql.NullString
	if p.ArtifactID != "" {
		if err := q.row("select compose_yaml,compose_checksum from artifacts where id=? and project_id=?", p.ArtifactID, p.ProjectID).Scan(&yaml, &sum); err != nil {
			return nil, err
		}
	}
	_, err := q.exec(`insert into artifacts(id,project_id,service_id,pipeline_run_id,artifact_type,storage_type,storage_key,server_id,
 checksum,size_bytes,archive_key,archive_image_id,archive_image_platform,artifact_name,artifact_kind,source_manifest,
 logical_artifact_id,physical_json,physical_key,artifact_definition_id,built_image_id,built_image_platform,image_build_recipe,
 rebuilt_from_artifact_id,rebuilt_from_image_id,rebuilt_from_server_id,source_commit,compose_yaml,compose_checksum,created_at)
 values(?,?,?,?,'DOCKER_IMAGE',?,?,?,?,?,?,?,?,?,'DOCKER_IMAGE',1,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, b.ID, p.ProjectID, p.ServiceID, p.RunID, storage, p.Reference, optionalString(p.ServerID),
		checksum, n, key, archiveID, platform, optionalString(p.Name), b.ID, encode(b.Physical), b.Key, optionalString(p.DefinitionID), b.ImageID, b.Platform, encode(p.Recipe),
		optionalString(p.ArtifactID), optionalString(p.OldImageID), optionalString(p.ServerID), source, yaml, sum, now())
	if err != nil {
		return nil, err
	}
	for i, s := range p.Recipe.Sources {
		var run, node any
		if s.Workspace != nil {
			run, node = s.Workspace.RunID, s.Workspace.NodeRunID
		}
		_, err = q.exec(`insert into artifact_sources(artifact_id,position,repository_id,commit_sha,git_ref,commit_subject,workspace_run_id,workspace_node_run_id,path)
 values(?,?,?,?,?,?,?,?,?)`, b.ID, i, s.RepositoryID, s.CommitSHA, optionalString(s.Ref), optionalString(s.Subject), run, node, optionalString(s.Path))
		if err != nil {
			return nil, err
		}
	}
	result := map[string]string{"artifactId": b.ID, "taskId": j.ID, "runId": p.RunID, "imageId": b.ImageID, "reference": p.Reference, "contextSha": p.SHA256}
	return result, q.audit("image.rebuild.complete", "artifact", b.ID, object{"taskId": j.ID, "runId": p.RunID, "imageId": b.ImageID, "reference": p.Reference})
}
