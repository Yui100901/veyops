package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/containerd/errdefs"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type dockerReader = dockerinventory.Reader

func dockerEndpoint(t sshTarget) string {
	fields := []any{t.ID, t.Host, t.Port, t.Username, t.Fingerprint, t.CredentialID, t.Nonce, t.Socket}
	b, _ := json.Marshal(fields)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (q *request) dockerTarget() (sshTarget, error) {
	id := chi.URLParam(q.Request, "id")
	if _, e := uuid.Parse(id); e != nil {
		return sshTarget{}, reject(400, "服务器 ID 无效")
	}
	targets, e := q.sshTargets([]string{id})
	if e != nil {
		return sshTarget{}, e
	}
	return targets[0], nil
}
func (q *request) readDocker(t sshTarget, f func(context.Context, *dockerReader) error) error {
	ctx, cancel := context.WithTimeout(q.Context(), 30*time.Second)
	defer cancel()
	return q.withDockerSocket(ctx, t, func(dial dockerendpoint.Dial) error {
		reader, e := dockerinventory.Open(t.Socket, dial)
		if e != nil {
			return e
		}
		defer reader.Close()
		return f(ctx, reader)
	})
}
func (q *request) withDockerSocket(ctx context.Context, t sshTarget, f func(dockerendpoint.Dial) error) error {
	release, e := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if e != nil {
		return e
	}
	defer release()
	return q.dialDockerSocket(ctx, t, f)
}

// The caller holds the connection slot until f has finished with the socket.
func (q *request) dialDockerSocket(ctx context.Context, t sshTarget, f func(dockerendpoint.Dial) error) error {
	return q.withDockerSSH(ctx, t, func(ssh *transport.SSHClient) error { return f(ssh.DialContext) })
}
func (q *request) withDockerSSH(ctx context.Context, t sshTarget, f func(*transport.SSHClient) error) error {
	if q.sshGuard != nil {
		if err := q.sshGuard(); err != nil {
			return err
		}
	}
	binding, e := q.checkBinding(t.CredentialID, "server", t.ID)
	if e != nil {
		return e
	}
	r := binding.row
	if field(r, "nonce") != t.Nonce {
		return reject(409, "服务器凭据已变化，请刷新")
	}
	vault := q.api.Vault
	if vault == nil {
		// Offline modules can start without a key. Resolve the installation key
		// when their first online check actually needs the server credential.
		key, err := secrets.Key()
		if err != nil {
			return reject(503, "在线核对需要配置平台凭据加密密钥")
		}
		vault, e = secrets.New(key)
		if e != nil {
			return e
		}
	}
	creds, e := vault.Open(secrets.Envelope{Nonce: t.Nonce, Ciphertext: field(r, "ciphertext"), Tag: field(r, "auth_tag")})
	if e != nil {
		return e
	}
	ssh, _, e := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.Fingerprint}, creds)
	if e != nil {
		return e
	}
	defer ssh.Close()
	if q.sshGuard != nil {
		if err := q.sshGuard(); err != nil {
			return err
		}
	}
	return f(ssh)
}
func (q *request) verifyDocker(t sshTarget) error {
	current, e := q.dockerTarget()
	if e != nil {
		return e
	}
	if dockerEndpoint(current) != dockerEndpoint(t) {
		return reject(409, "服务器连接身份已变化，请刷新")
	}
	return nil
}
func (a *API) dockerInventory(r chi.Router) {
	a.mountReportRoutes(r)
	a.direct(r, "POST", "images/diagnostics", 201, signed, (*request).imageDiagnostics)
	const rebuilds = "projects/{project}/image-rebuilds"
	a.route(r, "GET", rebuilds+"/artifacts/{artifact}", 200, signed, (*request).imageRebuildOrigin)
	a.route(r, "GET", rebuilds+"/servers/{server}/images/{image}", 200, signed, (*request).serverImageRebuilds)
	a.direct(r, "POST", "docker-evidence", 201, signed, (*request).fleetDoctor)
	a.direct(r, "GET", "images/servers/{id}", 200, signed, func(q *request) (any, error) { return q.imageInventory() })
	a.direct(r, "GET", "images/servers/{id}/images/{imageId}", 200, signed, func(q *request) (any, error) {
		id := chi.URLParam(q.Request, "imageId")
		if !dockerinventory.ImageID.MatchString(id) {
			return nil, reject(409, "请选择完整的镜像 ID")
		}
		t, e := q.dockerTarget()
		if e != nil {
			return nil, e
		}
		var result object
		e = q.readDocker(t, func(ctx context.Context, d *dockerReader) error {
			var err error
			result, err = d.ImageDetail(ctx, id)
			return err
		})
		if errdefs.IsNotFound(e) {
			return nil, reject(409, "镜像已删除，请刷新清单")
		}
		if e != nil {
			return nil, reject(502, "无法读取镜像详情")
		}
		return result, q.verifyDocker(t)
	})
	a.direct(r, "GET", "servers/{id}/runtime-services/container-config", 200, signed, func(q *request) (any, error) {
		ids := strings.Split(q.URL.Query().Get("ids"), ",")
		seen := map[string]bool{}
		for _, id := range ids {
			if !dockerinventory.ContainerID.MatchString(id) || seen[id] || len(ids) > 16 {
				return nil, reject(400, "请选择 1 至 16 个不同的容器实例")
			}
			seen[id] = true
		}
		t, e := q.dockerTarget()
		if e != nil {
			return nil, e
		}
		binding := q.URL.Query().Get("binding")
		if q.URL.Query().Has("binding") && (len(ids) != 1 || !dockerinventory.ContainerID.MatchString(binding)) {
			return nil, reject(400, "还原运行命令需要选择一个已绑定的容器")
		}
		var report dockerinventory.Report
		e = q.readDocker(t, func(ctx context.Context, d *dockerReader) error {
			var err error
			report, err = d.Export(ctx, ids)
			return err
		})
		if e != nil {
			return nil, reject(502, "无法获取当前容器配置")
		}
		if e = q.authorize(signed, false); e != nil {
			return nil, e
		}
		if e = q.verifyDocker(t); e != nil {
			return nil, e
		}
		if binding != "" {
			if len(report.Configs) != 1 || report.Configs[0].ID != ids[0] {
				return nil, reject(409, "原容器已失效或配置不可读，请刷新后重试")
			}
			if e = q.verifyRuntimeBinding(t, report.Configs[0].Source, binding); e != nil {
				return nil, e
			}
		}
		return report, nil
	})
	a.direct(r, http.MethodGet, "servers/{id}/runtime-services", 200, signed, (*request).runtimeInventory)
	const actions = "servers/{id}/runtime-services/actions"
	a.direct(r, http.MethodPost, actions, 201, operator, (*request).controlRuntime)
	a.route(r, http.MethodGet, actions, 200, signed, (*request).runtimeOperations)
	a.route(r, http.MethodGet, actions+"/{operation}", 200, signed, (*request).runtimeOperations)
	a.direct(r, http.MethodPost, actions+"/{operation}/check", 201, operator, (*request).checkRuntimeOperation)
}
func (q *request) imageInventory() (any, error) {
	t, e := q.dockerTarget()
	if e != nil {
		return nil, e
	}
	return q.imageInventoryFor(t, func() error { return q.verifyDocker(t) })
}
func (q *request) imageInventoryFor(t sshTarget, verify func() error) (object, error) {
	endpoint := dockerEndpoint(t)
	stamp := now()
	var rows []dockerinventory.Image
	e := q.readDocker(t, func(ctx context.Context, d *dockerReader) error { var err error; rows, err = d.Images(ctx); return err })
	if err := verify(); err != nil {
		return nil, err
	}
	result := object{"serverId": t.ID, "observedAt": stamp, "stale": e != nil}
	if e != nil {
		if errors.Is(e, transport.ErrChangedHostKey) {
			return nil, reject(409, "SSH 主机指纹已变化")
		}
		result["error"] = "无法获取当前镜像清单，请检查 SSH 连接、Docker 服务和账号权限。"
		result["observedAt"] = nil
		rows = []dockerinventory.Image{}
		cached, err := q.rows("select observed_at,images_json from server_image_inventories where server_id=? and endpoint=?", t.ID, endpoint)
		if err != nil {
			return nil, err
		}
		if len(cached) > 0 {
			result["observedAt"] = cached[0]["observed_at"]
			if err = json.Unmarshal([]byte(field(cached[0], "images_json")), &rows); err != nil {
				return nil, err
			}
		}
	} else {
		_, e = q.exec("insert into server_image_inventories(server_id,endpoint,observed_at,images_json) values(?,?,?,?) on conflict(server_id) do update set endpoint=excluded.endpoint,observed_at=excluded.observed_at,images_json=excluded.images_json where server_image_inventories.observed_at<=excluded.observed_at", t.ID, endpoint, stamp, encode(rows))
		if e != nil {
			return nil, e
		}
	}
	if e = q.linkImages(t.ID, t.Fingerprint, rows); e != nil {
		return nil, e
	}
	result["items"] = rows
	return result, nil
}
