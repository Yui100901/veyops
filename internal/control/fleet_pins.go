package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/transport"
)

func (q *request) protectFleetItem() (any, error) {
	id, e := resourceParam(q, "id")
	if e != nil {
		return nil, e
	}
	b, e := q.body("pin")
	if e != nil {
		return nil, e
	}
	pin, ok := b["pin"].(bool)
	if !ok {
		return nil, reject(400, "请选择是否保护资源")
	}
	var server, name, kind, raw string
	e = q.row("select server_id,name,item_kind,plan from docker_fleet_items where id=?", id).Scan(&server, &name, &kind, &raw)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, reject(404, "批次条目不存在")
	}
	if e != nil {
		return nil, e
	}
	var plan struct {
		Endpoint string
		Value    fleetResource
	}
	if json.Unmarshal([]byte(raw), &plan) != nil || plan.Value.Kind != kind || (kind != "volume" && kind != "image") || plan.Value.Name != name || plan.Value.Identity == "" {
		return nil, reject(400, "缺少有效的资源身份")
	}
	targets, e := q.sshTargets([]string{server})
	if e != nil {
		return nil, e
	}
	t := targets[0]
	if fleetEndpoint(t) != plan.Endpoint {
		return nil, reject(409, "服务器身份已变化，请重新预检")
	}
	ctx, cancel := context.WithTimeout(q.Context(), 45*time.Second)
	defer cancel()
	release, e := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if e != nil {
		return nil, e
	}
	defer release()
	e = q.withDockerSSH(ctx, t, func(ssh *transport.SSHClient) error {
		return withImageLock(ctx, ssh, func(active context.Context) error {
			engine, e := dockerendpoint.Open(t.Socket, ssh.DialContext)
			if e != nil {
				return e
			}
			defer engine.Close()
			if inspectFleetResource(active, engine, plan.Value).Status != "PRESENT" {
				return reject(409, "引擎或资源身份已变化或无法核实，请重新预检")
			}
			tx := *q
			tx.Request = q.Request.WithContext(active)
			_, e = tx.write(admin, false, func(tx *request) (any, error) {
				if e := tx.frozenHost(t); e != nil {
					return nil, e
				}
				action := "docker.fleet.unpin"
				var e error
				if pin {
					action = "docker.fleet.pin"
					_, e = tx.exec("insert into docker_fleet_pins(engine_id,kind,name,actor,created_at) values(?,?,?,?,?) on conflict(engine_id,kind,name) do nothing", plan.Value.Engine, kind, name, tx.user.ID, now())
				} else {
					_, e = tx.exec("delete from docker_fleet_pins where engine_id=? and kind=? and name=?", plan.Value.Engine, kind, name)
				}
				if e != nil {
					return nil, e
				}
				return nil, tx.audit(action, kind, name, object{"server": server})
			})
			return e
		})
	})
	if e != nil {
		var p *problem
		if errors.As(e, &p) {
			return nil, p
		}
		return nil, reject(502, "未能确认保护状态，请刷新批次记录")
	}
	return object{"pin": pin}, nil
}
