package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

type registrySnapshot struct {
	ID, RegistryURL    string
	CredentialID       *string
	CredentialRevision string
}
type imageAction struct {
	Operation, Reference, NewReference, ImageID, Destination, Directory, DeletionIdentity string
	EngineIDs                                                                             map[string]string
	Source                                                                                *sshTarget
	DestinationServerIDs                                                                  []string
	Registry                                                                              *registrySnapshot
	Archive                                                                               uploadManifest
	Container                                                                             createImageContainer
}

type imageConflict string

func (e imageConflict) Error() string { return string(e) }

type uncertainImage string

func (e uncertainImage) Error() string { return string(e) }

func imageResult(err error, evidence map[string]string) taskworker.Result {
	if err == nil {
		code := 0
		return taskworker.Result{Status: "SUCCESS", Exit: &code, ImageOperation: evidence}
	}
	var conflict imageConflict
	var unknown uncertainImage
	if errors.As(err, &unknown) {
		return taskworker.Result{Status: "NEEDS_ATTENTION", Message: string(unknown), ImageOperation: evidence}
	}
	message := "无法核查服务器、仓库或 Docker 引擎"
	if errors.As(err, &conflict) {
		message = string(conflict)
	}
	return taskworker.Result{Status: "FAILED", Message: message}
}

// Use the same remote flock as the artifact publisher. Loss of its SSH session
// cancels outstanding daemon requests before any further action can start.
func withImageLock(ctx context.Context, ssh *transport.SSHClient, work func(context.Context) error) error {
	s, err := ssh.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	in, err := s.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := s.StdoutPipe()
	if err != nil {
		return err
	}
	const command = `bash -eu -c 'lock="$HOME/.veyops/artifacts"; [[ "$(realpath -m -- "$lock")" == "$lock" ]]; mkdir -p -- "$lock"; exec 9<"$lock"; flock -x 9; echo VEYOPS_IMAGE_LOCKED; read -r done; [[ "$done" == release ]]'`
	if err = s.Start(command); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "VEYOPS_IMAGE_LOCKED\n" {
		return imageConflict("未取得服务器镜像操作锁")
	}
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan error, 1)
	go func() { err := s.Wait(); cancel(); exited <- err }()
	err = work(active)
	_, _ = io.WriteString(in, "release\n")
	in.Close()
	wait := <-exited
	if err != nil {
		return err
	}
	if wait != nil {
		return uncertainImage("镜像锁连接中断，请核对远端状态")
	}
	return nil
}

// Recheck the submitting user and the active attempt just before dispatch.
// This also works inside the deletion transaction, which owns SQLite's writer.
func (q *request) imageJobAccess(j *taskworker.Job, targets ...sshTarget) error {
	var allowed bool
	err := q.row(`select exists(select 1 from tasks t join users u on u.id=t.created_by
		where t.id=? and t.task_type='IMAGE_OPERATION' and t.deleted_at is null and t.status='RUNNING'
		and t.attempt_count=? and t.lease_owner=? and t.lease_expires_at>?
		and u.status='ACTIVE' and u.must_change_password=0 and u.role in ('ADMIN','OPERATOR'))`,
		j.ID, j.Attempt, j.Owner, now()).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return imageConflict("镜像任务租约或执行权限已变化")
	}
	ids := make([]string, len(targets))
	for i, t := range targets {
		ids[i] = t.ID
	}
	fresh, err := q.sshTargets(ids)
	if err != nil {
		return err
	}
	for i, t := range targets {
		if dockerEndpoint(fresh[i]) != dockerEndpoint(t) {
			return imageConflict("服务器或 SSH 身份已变化")
		}
	}
	return nil
}

func (a *API) ImageOperation(dir string) func(context.Context, *taskworker.Job, taskworker.Binding, func(context.Context) error) taskworker.Result {
	download := a.ImageDownload(dir)
	return func(ctx context.Context, j *taskworker.Job, b taskworker.Binding, fence func(context.Context) error) taskworker.Result {
		var p struct{ ImageOperation imageAction }
		if err := json.Unmarshal(j.Raw, &p); err != nil {
			return imageResult(err, nil)
		}
		m := p.ImageOperation
		if m.Operation == "EXPORT" && m.Destination == "DOWNLOAD" {
			return download(ctx, j, b, fence)
		}
		t := snapshotTarget(b)
		id := m.EngineIDs[t.ID]
		if len(m.DestinationServerIDs) > 0 || id == "" || m.Source != nil && dockerEndpoint(*m.Source) != dockerEndpoint(t) {
			return imageResult(imageConflict("任务与目标引擎快照不匹配"), nil)
		}
		q := a.recoveryRequest(ctx)
		verify := func(ctx context.Context) error {
			if err := fence(ctx); err != nil {
				return err
			}
			return q.imageJobAccess(j, t)
		}
		evidence := map[string]string{"operation": m.Operation, "engineId": id, "reference": m.Reference}
		if err := verify(ctx); err != nil {
			return imageResult(err, nil)
		}
		err := q.withDockerSSH(ctx, t, func(ssh *transport.SSHClient) error {
			c, err := dockerendpoint.Open(t.Socket, ssh.DialContext)
			if err != nil {
				return err
			}
			defer c.Close()
			return withImageLock(ctx, ssh, func(ctx context.Context) error {
				if err := verify(ctx); err != nil {
					return err
				}
				info, err := c.Info(ctx, client.InfoOptions{})
				if err != nil {
					return err
				}
				if info.Info.ID != id {
					return imageConflict("目标 Docker 引擎已变化")
				}
				switch m.Operation {
				case "EXPORT":
					return m.exportDirectory(ctx, c, ssh, j, dir, id, verify, evidence)
				case "IMPORT":
					return q.importImages(ctx, c, m, j, dir, t.ID, verify, evidence)
				case "CREATE_CONTAINER":
					return q.newImageContainer(ctx, c, m, j.ID, t.ID, evidence, verify)
				case "DELETE":
					return q.deleteReviewedImage(ctx, c, m, t.ID, evidence, func(w *request) error { return w.imageJobAccess(j, t) })
				default:
					return q.changeImage(ctx, c, m, t.ID, evidence, verify)
				}
			})
		})
		return imageResult(err, evidence)
	}
}

func (q *request) imageRegistryAuth(m imageAction, named reference.Named) (string, error) {
	if m.Registry == nil {
		if m.Operation == "PUSH" {
			return "", imageConflict("推送仓库未确认")
		}
		return "", nil
	}
	r := m.Registry
	row, err := q.registryRow(r.ID, false)
	if err != nil {
		return "", err
	}
	credential := ""
	if r.CredentialID != nil {
		credential = *r.CredentialID
	}
	if row["registry_url"] != r.RegistryURL || field(row, "credential_id") != credential || registryDomain(r.RegistryURL) != registryDomain(reference.Domain(named)) {
		return "", imageConflict("仓库或凭据已变化，请重新确认")
	}
	binding, err := q.registryBinding(row)
	if err != nil {
		return "", err
	}
	if binding.stamp != r.CredentialRevision {
		return "", imageConflict("仓库凭据版本已变化，请重新确认")
	}
	user, password, err := q.openRegistryBinding(binding)
	if err != nil {
		return "", err
	}
	return authconfig.Encode(registry.AuthConfig{Username: user, Password: password, ServerAddress: r.RegistryURL})
}

func inspectOptional(ctx context.Context, c *client.Client, ref string) (client.ImageInspectResult, error) {
	im, err := c.ImageInspect(ctx, ref)
	if errdefs.IsNotFound(err) {
		return client.ImageInspectResult{}, nil
	}
	return im, err
}

// The SDK distinguishes an explicit error frame from an uncertain transport
// close. A daemon rejection must remain visible even if the tag already existed.
func rejectedImageStream(err error, operation string) bool {
	return err != nil && strings.Contains(err.Error(), "docker "+operation+" failed:")
}

func (q *request) changeImage(ctx context.Context, c *client.Client, m imageAction, server string, evidence map[string]string, verify func(context.Context) error) error {
	sdk := images.Engine{Client: c}
	if m.Operation == "PULL" || m.Operation == "PUSH" {
		named, err := reference.ParseNormalizedNamed(m.Reference)
		if err != nil {
			return imageConflict("仓库引用无效")
		}
		ref := reference.TagNameOnly(named).String()
		if m.Operation == "PULL" {
			prior, err := inspectOptional(ctx, c, ref)
			if err != nil {
				return err
			}
			if _, fixed := named.(reference.Digested); !fixed {
				if err = q.imageWritable(server, ref, prior); err != nil {
					return err
				}
				if prior.ID != "" {
					users, err := c.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("ancestor", prior.ID)})
					if err != nil {
						return err
					}
					if len(users.Items) > 0 {
						return imageConflict("目标标签对应镜像有容器使用")
					}
				}
			}
			// Pin the distribution digest before pull, so an old local tag cannot
			// turn an interrupted pull into a false success.
			if err = verify(ctx); err != nil {
				return err
			}
			auth, err := q.imageRegistryAuth(m, named)
			if err != nil {
				return err
			}
			wanted, err := c.DistributionInspect(ctx, ref, client.DistributionInspectOptions{EncodedRegistryAuth: auth})
			if err != nil {
				return imageConflict("无法核查待拉取的仓库摘要")
			}
			digest := wanted.Descriptor.Digest.String()
			if !dockerinventory.ImageID.MatchString(digest) {
				return imageConflict("仓库摘要无效")
			}
			evidence["digest"] = digest
			if err = verify(ctx); err != nil {
				return err
			}
			auth, err = q.imageRegistryAuth(m, named)
			if err != nil {
				return err
			}
			_, opErr := sdk.Pull(ctx, ref, auth, nil)
			if rejectedImageStream(opErr, "pull") {
				return imageConflict("拉取进度流返回 Engine 错误")
			}
			got, err := inspectOptional(ctx, c, ref)
			full := reference.TrimNamed(named).Name() + "@" + digest
			if err != nil || got.ID == "" || !slices.ContainsFunc(got.RepoDigests, func(v string) bool { return canonicalImage(v) == canonicalImage(full) }) {
				if opErr != nil {
					return uncertainImage("拉取流中断或报错，目标未确认指定摘要")
				}
				return imageConflict("目标标签或分发摘要在拉取期间已变化")
			}
			evidence["imageId"] = got.ID
			return nil
		}
		src, err := c.ImageInspect(ctx, ref)
		if err != nil || src.ID != m.ImageID {
			return imageConflict("所选镜像或标签已变化")
		}
		if err = verify(ctx); err != nil {
			return err
		}
		auth, err := q.imageRegistryAuth(m, named)
		if err != nil {
			return err
		}
		receipt, opErr := sdk.Push(ctx, ref, auth, nil)
		if rejectedImageStream(opErr, "push") {
			return imageConflict("推送进度流返回 Engine 错误")
		}
		expected := receipt.ManifestDigest
		if expected == "" && src.Descriptor != nil {
			expected = src.Descriptor.Digest
		}
		remote, checkErr := c.DistributionInspect(ctx, ref, client.DistributionInspectOptions{EncodedRegistryAuth: auth})
		local, localErr := c.ImageInspect(ctx, ref)
		if expected == "" || checkErr != nil || remote.Descriptor.Digest != expected || localErr != nil || local.ID != m.ImageID {
			if opErr != nil {
				return uncertainImage("推送流中断或报错，请核对仓库标签和分发摘要")
			}
			return uncertainImage("仓库标签或本地镜像已变化，推送摘要未获确认")
		}
		evidence["imageId"] = src.ID
		evidence["digest"] = expected.String()
		return nil
	}
	src, err := c.ImageInspect(ctx, m.Reference)
	if err != nil || src.ID != m.ImageID {
		return imageConflict("所选镜像或标签已变化")
	}
	switch m.Operation {
	case "TAG":
		prior, err := inspectOptional(ctx, c, m.NewReference)
		if err != nil {
			return err
		}
		if prior.ID != "" && prior.ID != src.ID {
			return imageConflict("目的标签已经指向其他镜像")
		}
		if prior.ID == "" {
			if err = q.imageWritable(server, m.NewReference, prior); err != nil {
				return err
			}
			if err = verify(ctx); err != nil {
				return err
			}
			_, _ = c.ImageTag(ctx, client.ImageTagOptions{Source: src.ID, Target: m.NewReference})
		}
		got, err := c.ImageInspect(ctx, m.NewReference)
		if err != nil || got.ID != src.ID {
			return uncertainImage("新标签身份核验失败")
		}
		evidence["tag"] = m.NewReference
	case "UNTAG":
		tags := []string{}
		for _, tag := range src.RepoTags {
			if tag != "<none>:<none>" {
				tags = append(tags, canonicalImage(tag))
			}
		}
		if !slices.Contains(tags, canonicalImage(m.Reference)) || len(slices.Compact(slices.Sorted(slices.Values(tags)))) < 2 {
			return imageConflict("最后一个本地标签需先预览删除影响")
		}
		if err = q.imageWritable(server, m.Reference, src); err != nil {
			return err
		}
		if err = verify(ctx); err != nil {
			return err
		}
		_, _ = c.ImageRemove(ctx, m.Reference, client.ImageRemoveOptions{})
		got, err := inspectOptional(ctx, c, m.Reference)
		kept, ke := c.ImageInspect(ctx, src.ID)
		if err != nil || got.ID != "" || ke != nil || kept.ID != src.ID {
			return uncertainImage("移除标签后的镜像身份未确认")
		}
	default:
		return fmt.Errorf("unknown operation")
	}
	evidence["imageId"] = src.ID
	return nil
}
