package control

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/containerd/errdefs"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"golang.org/x/crypto/ssh"
)

type runtimeAction struct {
	requestID, server, kind, id, action, newName, binding, failure string
}

func validRuntimeInstance(kind, id string) bool {
	return kind == "DOCKER" && dockerinventory.ContainerID.MatchString(id) ||
		kind == "SYSTEMD" && len(id) <= 255 && validUnit.MatchString(id) && !strings.HasPrefix(id, "-") && !strings.HasSuffix(id, "@.service")
}

func (q *request) parseRuntimeAction() (runtimeAction, error) {
	var a runtimeAction
	server, err := resourceParam(q, "id")
	if err != nil {
		return a, err
	}
	b, err := q.body("type", "id", "action", "requestId", "newName", "binding")
	if err != nil {
		return a, err
	}
	a = runtimeAction{requestID: field(b, "requestId"), server: server, kind: field(b, "type"), id: field(b, "id"), action: field(b, "action"), newName: field(b, "newName")}
	a.binding, err = optionalRuntimeBinding(b)
	if err != nil {
		return a, err
	}
	if _, err := uuid.Parse(a.requestID); len(a.requestID) != 36 || err != nil {
		return a, reject(400, "请求标识无效")
	}
	if !validRuntimeInstance(a.kind, a.id) {
		return a, reject(400, "服务实例标识无效")
	}
	switch a.action {
	case "START", "STOP", "RESTART":
	case "RENAME", "REMOVE":
		if a.binding != "" {
			return a, reject(400, "服务入口仅支持启动、停止和重启")
		}
		if a.kind != "DOCKER" {
			return a, reject(400, "仅容器支持重命名和删除")
		}
	default:
		return a, reject(400, "服务操作无效")
	}
	_, supplied := b["newName"]
	if a.action == "RENAME" && !newContainerName.MatchString(a.newName) || a.action != "RENAME" && supplied {
		return a, reject(400, "重命名需要有效的新名称")
	}
	return a, nil
}

// Resolve the request ID before inspecting the server. A successful remove
// must be replayable after the container itself has disappeared.
func (a runtimeAction) replay(q *request) (any, error) {
	rows, err := q.rows(runtimeOperationSelect+" where id=?", a.requestID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	row := rows[0]
	if row["actor_id"] != q.user.ID || row["server_id"] != a.server || row["type"] != a.kind ||
		row["instance_id"] != a.id || row["action"] != a.action || (a.action == "RENAME" && row["name"] != a.newName) {
		return nil, reject(409, "该请求标识已用于另一项操作")
	}
	if row["status"] == "UNCERTAIN" {
		return q.refreshRuntimeOperation(row)
	}
	return row, nil
}

func (a runtimeAction) detail(item runtimeLogIdentity) object {
	d := object{"operationId": a.requestID, "type": a.kind, "instance": a.id, "name": item.Name, "action": a.action}
	if a.action == "RENAME" {
		d["newName"] = a.newName
	}
	return d
}

func (a runtimeAction) claim(q *request, t sshTarget, item runtimeLogIdentity) (bool, error) {
	// Both the request ID and the active instance are unique in the database.
	// Commit the audit and concrete service links before any remote write.
	claimed, err := q.write(operator, false, func(q *request) (any, error) {
		if err := q.verifyDocker(t); err != nil {
			return nil, err
		}
		if a.kind == "DOCKER" {
			// Docker can expose a new candidate before the create response
			// reaches the worker. Require both its label and its staged name.
			staged := ""
			if item.Name == "veyops-next-"+item.Recreation {
				staged = item.Recreation
			}
			if err := q.lockContainerMutation(item.Engine, item.ID, staged); err != nil {
				return nil, err
			}
		}
		name := item.Name
		if a.action == "RENAME" {
			name = a.newName
		}
		res, err := q.exec(`insert into runtime_operations(id,actor_id,server_id,instance_id,name,type,action,engine_id,status,created_at)
			values(?,?,?,?,?,?,?,nullif(?,''),'PROCESSING',?) on conflict do nothing`,
			a.requestID, q.user.ID, a.server, a.id, name, a.kind, a.action, item.Engine, now())
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return false, err
		}
		items := []dockerinventory.Instance{item.instance()}
		if err := q.linkRuntimeInstances(a.server, a.kind, items); err != nil {
			return nil, err
		}
		if err := requireRuntimeBinding(t, items[0], a.binding); err != nil {
			return nil, err
		}
		for _, link := range items[0].Associations {
			if field(link, "locationId") == "" || link["candidate"] == true {
				continue
			}
			if _, err := q.exec(`insert into runtime_change_links(operation_id,location_id,project_id,service_id) values(?,?,?,?)`,
				a.requestID, link["locationId"], link["projectId"], link["serviceId"]); err != nil {
				return nil, err
			}
		}
		return true, q.audit("runtime_service.request", "server", a.server, a.detail(item))
	})
	return claimed == true, err
}

func (q *request) controlRuntime() (any, error) {
	a, err := q.parseRuntimeAction()
	if err != nil {
		return nil, err
	}
	if err = q.expireRuntimeOperations(a.server); err != nil {
		return nil, err
	}
	if row, err := a.replay(q); err != nil || row != nil {
		return row, err
	}
	target, err := q.dockerTarget()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(q.Context(), 20*time.Second)
	probe := *q
	probe.Request = q.Request.WithContext(ctx)
	item, err := probe.runtimeLogInstance(target, a.kind, a.id)
	cancel()
	if err != nil {
		if row, replayErr := a.replay(q); replayErr != nil || row != nil {
			return row, replayErr
		}
		return nil, err
	}
	if item.Project != "" && (a.action == "REMOVE" || a.action == "RENAME") {
		return nil, reject(409, "该容器由 Compose 项目管理，请在项目发布中修改")
	}
	ok, err := a.claim(q, target, item)
	if err != nil {
		return nil, err
	}
	if !ok {
		if row, err := a.replay(q); err != nil || row != nil {
			return row, err
		}
		return nil, reject(409, "此实例有另一项操作正在处理，可在最近操作中核对状态")
	}
	status := a.dispatch(q, target, item)
	row, err := a.finish(q, item, status)
	if err != nil {
		return nil, err
	}
	observed, err := q.refreshRuntimeOperation(row)
	if err == nil && status == "FAILED" {
		observed.(object)["failure"] = a.failure
	}
	return observed, err
}

// A disconnected caller must not prevent us from recording a known result.
// An expired claim is never promoted by a late response.
func (a runtimeAction) finish(q *request, item runtimeLogIdentity, status string) (object, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(q.Context()), 5*time.Second)
	defer cancel()
	r := *q
	r.Request = q.Request.WithContext(ctx)
	result, err := r.jobTransaction(func() (any, error) {
		res, err := r.exec(`update runtime_operations set status=? where id=? and actor_id=? and server_id=? and status='PROCESSING'`,
			status, a.requestID, r.user.ID, a.server)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n == 1 {
			d := a.detail(item)
			d["status"], d["success"] = status, status == "SUCCEEDED"
			if status == "FAILED" {
				d["failure"] = a.failure
			}
			if err := r.audit("runtime_service."+strings.ToLower(a.action), "server", a.server, d); err != nil {
				return nil, err
			}
		}
		return r.operationOnServer(a.server, a.requestID)
	})
	if err != nil {
		return nil, err
	}
	return result.(object), nil
}

func (a runtimeAction) active(q *request, t sshTarget, item runtimeLogIdentity) bool {
	if q.authorize(operator, false) != nil || q.verifyDocker(t) != nil || q.verifyRuntimeBinding(t, item.instance(), a.binding) != nil {
		return false
	}
	var active bool
	err := q.row(`select exists(select 1 from runtime_operations where id=? and actor_id=? and server_id=? and status='PROCESSING')`,
		a.requestID, q.user.ID, a.server).Scan(&active)
	return err == nil && active
}

func (a *runtimeAction) dispatch(req *request, t sshTarget, item runtimeLogIdentity) string {
	ctx, cancel := context.WithTimeout(req.Context(), 90*time.Second)
	defer cancel()
	q := *req
	q.Request = req.Request.WithContext(ctx)
	status := "FAILED"
	a.failure = "服务器连接或权限核验失败，请刷新后重试"
	if a.kind == "DOCKER" {
		_ = q.runtimeDockerTimeout(t, "无法操作容器", 90*time.Second, func(c *client.Client, daemon string) error {
			a.failure = "引擎、容器身份或服务绑定已变化，请刷新清单"
			if daemon != item.Engine {
				return nil
			}
			current, err := inspectLogContainer(ctx, c, daemon, a.id)
			if err != nil || current.Project != item.Project || current.Name != item.Name || !a.active(&q, t, current) {
				return nil
			}
			a.failure = "Docker 拒绝本次操作，请核对容器状态和权限"
			switch a.action {
			case "START":
				_, err = c.ContainerStart(ctx, a.id, client.ContainerStartOptions{})
			case "STOP":
				_, err = c.ContainerStop(ctx, a.id, client.ContainerStopOptions{})
			case "RESTART":
				_, err = c.ContainerRestart(ctx, a.id, client.ContainerRestartOptions{})
			case "RENAME":
				_, err = c.ContainerRename(ctx, a.id, client.ContainerRenameOptions{NewName: a.newName})
			case "REMOVE":
				if !slices.Contains([]string{"created", "exited", "dead"}, current.State) {
					return nil
				}
				_, err = c.ContainerRemove(ctx, a.id, client.ContainerRemoveOptions{})
			default:
				return nil
			}
			switch {
			case err == nil:
				status = "SUCCEEDED"
			case errdefs.IsConflict(err), errdefs.IsInvalidArgument(err), errdefs.IsNotFound(err), errdefs.IsPermissionDenied(err), errdefs.IsUnauthorized(err), errdefs.IsAlreadyExists(err):
				status = "FAILED"
			default:
				status = "UNCERTAIN"
			}
			return nil
		})
		return status
	}
	release, err := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return status
	}
	defer release()
	_ = q.withDockerSSH(ctx, t, func(c *transport.SSHClient) error {
		s, err := c.NewSession()
		if err != nil {
			return err
		}
		defer s.Close()
		if !a.active(&q, t, item) {
			a.failure = "权限、服务器或服务绑定已变化，请刷新清单"
			return nil
		}
		// Only the three allow-listed verbs and a validated unit reach systemctl.
		err = s.Run("systemctl --no-ask-password " + strings.ToLower(a.action) + " -- " + shellArgument(a.id))
		var exit *ssh.ExitError
		switch {
		case err == nil:
			status = "SUCCEEDED"
		case errors.As(err, &exit) && exit.Signal() == "" && exit.ExitStatus() >= 0:
			a.failure = "systemctl 返回退出码 " + strconv.Itoa(exit.ExitStatus()) + "，请检查单元状态和管理权限"
			status = "FAILED"
		default:
			status = "UNCERTAIN"
		}
		return nil
	})
	return status
}
