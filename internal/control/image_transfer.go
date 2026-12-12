package control

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/taskworker"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/moby/moby/client"
)

func snapshotTarget(b taskworker.Binding) sshTarget {
	t := b.Target
	return sshTarget{ID: t.ID, Name: t.Name, Host: t.Host, Port: t.Port, Username: t.Username, Socket: t.DockerSocketPath, CredentialID: t.CredentialID, Fingerprint: t.HostKeyFingerprint, Nonce: t.CredentialNonce}
}

func (a *API) ImageTransfer(dir string) func(context.Context, *taskworker.Job, []taskworker.Binding, func(context.Context) error, func(taskworker.Binding, taskworker.Result) error) error {
	return func(ctx context.Context, j *taskworker.Job, bindings []taskworker.Binding, verify func(context.Context) error, finish func(taskworker.Binding, taskworker.Result) error) error {
		var p struct{ ImageOperation imageAction }
		if err := json.Unmarshal(j.Raw, &p); err != nil {
			return err
		}
		m := p.ImageOperation
		if m.Source == nil || len(m.DestinationServerIDs) == 0 || (m.Operation != "MIGRATE" && (m.Operation != "EXPORT" || m.Destination != "SERVER_DIRECTORY")) {
			return errors.New("invalid image transfer")
		}
		src := *m.Source
		byID := map[string]taskworker.Binding{}
		for _, b := range bindings {
			byID[b.Target.ID] = b
		}
		if dockerEndpoint(snapshotTarget(byID[src.ID])) != dockerEndpoint(src) {
			return imageConflict("来源服务器快照不符")
		}
		if len(byID) != len(distinct(append(slices.Clone(m.DestinationServerIDs), src.ID))) {
			return imageConflict("目标集合不符")
		}
		for _, id := range m.DestinationServerIDs {
			if _, ok := byID[id]; !ok {
				return imageConflict("目标缺失")
			}
		}
		tmp, err := os.MkdirTemp(dir, ".image-transfer-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		q := a.recoveryRequest(ctx)
		check := func(ctx context.Context, t sshTarget) error {
			if err := verify(ctx); err != nil {
				return err
			}
			return q.imageJobAccess(j, src, t)
		}
		var archive imagearchive.Evidence
		err = check(ctx, src)
		if err == nil {
			err = q.withDockerSocket(ctx, src, func(dial dockerendpoint.Dial) error {
				c, err := dockerendpoint.Open(src.Socket, dial)
				if err != nil {
					return err
				}
				defer c.Close()
				archive, err = imagearchive.ExportDownload(ctx, c, tmp, j.ID, j.LogKey, m.EngineIDs[src.ID], m.Reference, m.ImageID, func(ctx context.Context) error { return check(ctx, src) })
				return err
			})
		}
		if err != nil {
			for _, b := range bindings {
				if e := finish(b, imageResult(imageConflict(imagearchive.FailureMessage(err)), nil)); e != nil {
					return e
				}
			}
			return nil
		}
		sourceResult := taskworker.Result{Status: "FAILED", Message: "目标未接收镜像"}
		sourceIsDestination := slices.Contains(m.DestinationServerIDs, src.ID)
		for _, id := range m.DestinationServerIDs {
			b := byID[id]
			t := snapshotTarget(b)
			evidence := map[string]string{"operation": m.Operation, "imageId": m.ImageID, "sourceEngineId": archive.EngineID, "checksum": archive.Checksum}
			do := func() error {
				if err := check(ctx, t); err != nil {
					return err
				}
				release, err := a.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), true)
				if err != nil {
					return err
				}
				defer release()
				f, err := imagearchive.OpenDownload(tmp, j.ID, j.LogKey)
				if err != nil {
					return err
				}
				defer f.Close()
				return q.withDockerSSH(ctx, t, func(ssh *transport.SSHClient) error {
					if m.Operation == "EXPORT" {
						if !validExportDir(m.Directory) {
							return imageConflict("导出目录无效")
						}
						return publishImageArchive(ctx, ssh, m.Directory, m.archiveName(), archive, f, func(ctx context.Context) error { return check(ctx, t) }, evidence)
					}
					c, err := dockerendpoint.Open(t.Socket, ssh.DialContext)
					if err != nil {
						return err
					}
					defer c.Close()
					return withImageLock(ctx, ssh, func(ctx context.Context) error {
						if err := check(ctx, t); err != nil {
							return err
						}
						info, err := c.Info(ctx, client.InfoOptions{})
						if err != nil || info.Info.ID != m.EngineIDs[t.ID] {
							return imageConflict("目标 Docker 引擎已变化")
						}
						v, err := c.ServerVersion(ctx, client.ServerVersionOptions{})
						if err != nil {
							return err
						}
						osName, rest, _ := strings.Cut(archive.Platform, "/")
						arch, variant, _ := strings.Cut(rest, "/")
						hostVariant := ""
						if arch == "arm" && strings.HasPrefix(info.Info.Architecture, "armv") && len(info.Info.Architecture) > 4 {
							hostVariant = "v" + info.Info.Architecture[4:5]
						}
						if osName != v.Os || arch != v.Arch || !supportsVariant(arch, variant, hostVariant) {
							return imageConflict("源与目标平台不一致")
						}
						tag := m.Reference != m.ImageID && !strings.Contains(m.Reference, "@")
						if tag {
							prior, err := inspectOptional(ctx, c, m.Reference)
							if err != nil {
								return err
							}
							if prior.ID != "" && prior.ID != m.ImageID {
								return imageConflict("目标标签已用于其他镜像")
							}
							if err = q.imageWritable(t.ID, m.Reference, prior); err != nil {
								return err
							}
						}
						got, err := inspectOptional(ctx, c, m.ImageID)
						if err != nil {
							return err
						}
						if got.ID == "" {
							if err = check(ctx, t); err != nil {
								return err
							}
							_, loadErr := (images.Engine{Client: c}).Load(ctx, f, nil)
							if rejectedImageStream(loadErr, "load") {
								return imageConflict("加载进度流返回 Engine 错误")
							}
							got, err = c.ImageInspect(ctx, m.ImageID)
							if err != nil || got.ID != m.ImageID {
								if loadErr != nil {
									return uncertainImage("加载流错误，目标镜像身份未确认")
								}
								return imageConflict("加载后缺少来源镜像 ID")
							}
						}
						if tag {
							if err = check(ctx, t); err != nil {
								return uncertainImage("镜像已存在，权限或目标发生变化，请核查后再打标")
							}
							_, _ = c.ImageTag(ctx, client.ImageTagOptions{Source: m.ImageID, Target: m.Reference})
							tagged, err := c.ImageInspect(ctx, m.Reference)
							if err != nil || tagged.ID != m.ImageID {
								return uncertainImage("目标标签身份未获确认")
							}
						}
						evidence["engineId"] = info.Info.ID
						return nil
					})
				})
			}
			r := imageResult(do(), evidence)
			if t.ID == src.ID {
				sourceResult = r
				continue
			}
			if !sourceIsDestination && (r.Status == "SUCCESS" || sourceResult.Status != "SUCCESS") {
				sourceResult = r
			}
			if err := finish(b, r); err != nil {
				return err
			}
		}
		return finish(byID[src.ID], sourceResult)
	}
}
