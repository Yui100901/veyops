package control

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/modules"
	"github.com/Yui100901/veyops/internal/taskworker"
)

// One supervisor belongs to the embedded worker. It sleeps on a generation
// signal while idle. The database, not a channel or an HTTP request, owns
// the in-flight operation and its deadline.
func (a *API) ModuleSupervisor(queue *taskworker.Queue) func(context.Context) {
	a.moduleOwner = queue.CheckOwner
	return func(ctx context.Context) {
		for ctx.Err() == nil {
			changed := a.Plan.Changed()
			q := a.recoveryRequest(ctx)
			c, e := q.latestModuleChange()
			if e == nil && !c.busy() {
				select {
				case <-ctx.Done():
					return
				case <-changed:
					continue
				}
			}
			if e == nil && c.Revision == a.Plan.Revision() {
				e = q.advanceModule(c, queue)
			}
			if e != nil && ctx.Err() == nil {
				log.Printf("module transition: %v", e)
				if c != nil && c.busy() {
					_, _ = q.exec("update module_changes set problem=?,updated_at=? where revision=? and phase=? and problem=''", "等待恢复，请检查执行器租约、任务快照及服务日志。已暂停的任务不会重发。", now(), c.Revision, c.Phase)
				}
			}
			delay := 200 * time.Millisecond
			if e != nil {
				delay = 2 * time.Second
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			case <-time.After(delay):
			}
		}
	}
}

func (q *request) advanceModule(c *moduleChange, worker *taskworker.Queue) error {
	a, p := q.api, q.api.Plan
	phase, message := "DISABLED", ""
	desired := c.enabled
	if c.Phase == "DRAINING" {
		done, e := q.drainPass(c, worker)
		if e != nil || !done {
			return e
		}
	} else if c.Phase == "ENABLING" {
		// Network preflights must never hold the write transaction or the
		// admission barrier of an unrelated module.
		phase = "ENABLED"
		if problem := q.probeModule(c); problem != "" {
			phase, message = "FAILED", problem
		}
	} else {
		return nil
	}
	defer p.Exclusive()()
	if p.Revision() != c.Revision {
		return nil
	}
	if phase == "ENABLED" && c.includes("wss") && a.SetDeviceListener != nil {
		if e := a.SetDeviceListener(true); e != nil {
			phase, message = "FAILED", "无法启用 WSS，请检查设备监听端口和证书"
		}
	}
	keepListener := false
	defer func() {
		if c.includes("wss") && !keepListener && a.SetDeviceListener != nil && c.Action == "ENABLE" {
			_ = a.SetDeviceListener(false)
		}
	}()
	_, err := q.jobTransaction(func() (any, error) {
		if e := q.ownerGuard(q.Context(), q.tx); e != nil {
			return nil, e
		}
		if e := q.graphLock(); e != nil {
			return nil, e
		}
		if phase == "ENABLED" {
			ok, details, e := q.revalidateEnable(c)
			if e != nil {
				return nil, e
			}
			message = details
			if !ok {
				phase = "FAILED"
			} else {
				desired = c.Impact.Enabled
			}
		}
		updated, e := q.exec("update module_changes set phase=?,enabled_json=?,problem=?,updated_at=? where revision=? and phase=?", phase, encode(desired), message, now(), c.Revision, c.Phase)
		if e != nil {
			return nil, e
		}
		if n, _ := updated.RowsAffected(); n != 1 {
			return nil, errors.New("模块变更已由其他执行端处理")
		}
		return nil, q.audit("module.transition", "module", c.Module, object{"phase": phase, "revision": c.Revision, "affected": c.Impact.Affected, "message": message})
	})
	if err != nil {
		return err
	}
	if e := p.Publish(c.Revision, desired, nil); e != nil {
		return e
	}
	keepListener = phase == "ENABLED"
	if phase == "DISABLED" && c.includes("wss") && a.SetDeviceListener != nil {
		_ = a.SetDeviceListener(false)
	}
	if a.WakeWorker != nil {
		a.WakeWorker()
	}
	return nil
}

func (q *request) probeModule(c *moduleChange) string {
	ctx, cancel := context.WithTimeout(q.Context(), 25*time.Second)
	defer cancel()
	a := q.api
	p, e := modules.Resolve(strings.Join(c.Impact.Enabled, ","))
	if e != nil || a.CheckBackgroundModules(ctx, p.Legacy(ModuleNames())) != nil {
		return "依赖或数据库结构不兼容，请检查安装和迁移版本"
	}
	for _, v := range c.Impact.Items {
		if v.Status != "ACTIVE" {
			continue
		}
		if v.Kind == "CONNECTION" {
			var protocol, credential string
			if e = q.row("select protocol,credential_id from node_endpoints where id=?", v.ID).Scan(&protocol, &credential); e != nil {
				return "接入已变化，请重新预检"
			}
			if _, _, e = q.gatewayKey(credential); e != nil {
				return "接入凭据不可用，请检查凭据状态与用途"
			}
			if protocol == "MQTT" && a.probeMQTT(ctx, v.ID) != nil {
				return "MQTT 连接或订阅测试失败，请检查 Broker、网络、证书和凭据后重试"
			}
		}
		if v.Kind == "GATEWAY" {
			var id string
			if e = q.row("select credential_id from node_gateways where id=?", v.ID).Scan(&id); e != nil {
				return "网关配置已变化，请重新预检"
			}
			if _, _, e = q.gatewayKey(id); e != nil {
				return "HTTPS 网关凭据不可用，请检查凭据状态与用途"
			}
		}
	}
	if c.includes("wss") && a.SetDeviceListener == nil && slices.ContainsFunc(c.Impact.Items, func(v moduleItem) bool { return v.Kind == "CONNECTION" && v.Status == "ACTIVE" }) {
		return "请配置 WSS 监听地址、证书及私钥"
	}
	if c.includes("operations") && a.SeedPlans(ctx) != nil {
		return "运维方案初始化失败，请检查数据库"
	}
	return ""
}

func (q *request) revalidateEnable(c *moduleChange) (bool, string, error) {
	var admin bool
	e := q.row(`select exists(select 1 from users u where u.id=? and u.status='ACTIVE' and u.role='ADMIN'
 and not exists(select 1 from system_settings s where s.key='access:user:'||u.id))`, c.Actor).Scan(&admin)
	if e != nil {
		return false, "", e
	}
	if !admin {
		return false, "变更人授权已失效，请由管理员重新预检", nil
	}
	q.user.ID = c.Actor
	current, e := q.inspectModule(c.Module, "ENABLE", c.Impact.Revision)
	q.user.ID = ""
	if e != nil {
		return false, "", e
	}
	if current.Token != c.Impact.Token {
		return false, "预检后凭据、授权、版本或影响范围已变化，请重新确认", nil
	}
	p, e := modules.Resolve(strings.Join(current.Enabled, ","))
	if e != nil {
		return false, "模块依赖已变化", nil
	}
	warning := ""
	for _, v := range current.Items {
		switch v.Kind {
		case "CONNECTION":
			if v.Status == "ACTIVE" && c.includes("wss") && !q.api.socketListening.Load() {
				var protocol string
				if e = q.row("select protocol from node_endpoints where id=?", v.ID).Scan(&protocol); e != nil {
					return false, "", e
				}
				if protocol == "WSS" {
					return false, "请配置 WSS 设备监听地址和证书", nil
				}
			}
		case "TASK", "RUN":
			return false, "存在未完成的旧任务，请先核实状态", nil
		case "GRANT":
			rows, e := q.grants(v.Project, v.ID)
			if e != nil {
				return false, "", e
			}
			if len(rows) != 1 || q.verifyGrant(rows[0], p.Has) != nil {
				warning = "有授权或能力版本已失效，相关操作仍需重新授权。"
			}
		}
	}
	return true, warning, nil
}
