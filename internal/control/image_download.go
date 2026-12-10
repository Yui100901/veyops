package control

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/imagearchive"
	"github.com/Yui100901/veyops/internal/taskworker"
)

// ImageDownload consumes the same immutable snapshot written by the images API.
func (a *API) ImageDownload(dir string) func(context.Context, *taskworker.Job, taskworker.Binding, func(context.Context) error) taskworker.Result {
	return func(ctx context.Context, j *taskworker.Job, b taskworker.Binding, fence func(context.Context) error) taskworker.Result {
		var p struct {
			ImageOperation struct {
				Operation, Destination, Reference, ImageID string
				EngineIDs                                  map[string]string
				Source                                     sshTarget
				DestinationServerIDs                       []string
			}
		}
		m := &p.ImageOperation
		fail := func(s string) taskworker.Result { return taskworker.Result{Status: "FAILED", Message: s} }
		if json.Unmarshal(j.Raw, &p) != nil || m.Operation != "EXPORT" || m.Destination != "DOWNLOAD" || len(m.DestinationServerIDs) != 0 || len(m.EngineIDs) != 1 || m.EngineIDs[b.Target.ID] == "" {
			return fail("下载任务快照无效")
		}
		snapshot := sshTarget{ID: b.Target.ID, Host: b.Target.Host, Port: b.Target.Port, Username: b.Target.Username, Socket: b.Target.DockerSocketPath, CredentialID: b.Target.CredentialID, Fingerprint: b.Target.HostKeyFingerprint, Nonce: b.Target.CredentialNonce}
		if dockerEndpoint(snapshot) != dockerEndpoint(m.Source) {
			return fail("来源服务器与任务目标不匹配")
		}
		q := a.recoveryRequest(ctx)
		verify := func(ctx context.Context) error {
			if e := fence(ctx); e != nil {
				return e
			}
			ts, e := q.sshTargets([]string{snapshot.ID})
			if e != nil || len(ts) != 1 || dockerEndpoint(ts[0]) != dockerEndpoint(snapshot) {
				return errors.New("来源服务器连接身份已变化")
			}
			return nil
		}
		if e := verify(ctx); e != nil {
			return fail("来源服务器或任务状态已变化")
		}
		var receipt imagearchive.Evidence
		message := "无法连接来源服务器或 Docker 引擎"
		e := q.dialDockerSocket(ctx, snapshot, func(dial dockerendpoint.Dial) error {
			c, e := dockerendpoint.Open(snapshot.Socket, dial)
			if e != nil {
				return e
			}
			defer c.Close()
			receipt, e = imagearchive.ExportDownload(ctx, c, dir, j.ID, j.LogKey, m.EngineIDs[snapshot.ID], m.Reference, m.ImageID, verify)
			if e != nil {
				message = imagearchive.FailureMessage(e)
			}
			return e
		})
		if e != nil {
			return fail(message)
		}
		code := 0
		return taskworker.Result{Status: "SUCCESS", Exit: &code, ImageArchive: &receipt}
	}
}
