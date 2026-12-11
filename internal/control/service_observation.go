package control

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/dockerinventory"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/moby/moby/client"
)

type observedInstance struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	State     string  `json:"state"`
	Restarts  *int    `json:"restarts"`
	StartedAt *string `json:"startedAt"`
	RunToken  *string `json:"runToken"`
	ExitCode  *int    `json:"exitCode"`
}
type runtimeReading struct {
	status, message string
	instances       []observedInstance
}

var serviceStates = map[string]string{"PENDING": "等待采样", "RUNNING": "运行中", "STOPPED": "已停止", "FAILED": "运行故障", "RESTARTING": "正在重启", "MISSING": "未找到部署实例", "UNREACHABLE": "无法连接服务器", "UNKNOWN": "无法读取运行状态"}

func serviceState(status string) runtimeReading {
	return runtimeReading{status, serviceStates[status], []observedInstance{}}
}
func runtimeSummary(instances []observedInstance) runtimeReading {
	for _, state := range []string{"FAILED", "RESTARTING", "STOPPED", "UNKNOWN", "RUNNING"} {
		var names []string
		for _, i := range instances {
			if i.State == state {
				label := i.Name
				if state == "FAILED" && i.ExitCode != nil && *i.ExitCode != 0 {
					label += fmt.Sprintf("（退出码 %d）", *i.ExitCode)
				}
				names = append(names, label)
			}
		}
		if len(names) > 0 {
			return runtimeReading{state, strings.Join(names, "、") + " " + serviceStates[state], instances}
		}
	}
	return serviceState("MISSING")
}
func optionalString(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}
func readUnitState(c *transport.SSHClient, unit string) runtimeReading {
	unknown := serviceState("UNKNOWN")
	if !unitName.MatchString(unit) || strings.HasPrefix(unit, "-") || len(unit) > 255 {
		return unknown
	}
	s, e := c.NewSession()
	if e != nil {
		return unknown
	}
	defer s.Close()
	var out snapshotBuffer
	s.Stdout = &out
	s.Stderr = io.Discard
	e = s.Run("LC_ALL=C systemctl show --property=LoadState,ActiveState,SubState,NRestarts,InvocationID,ExecMainStartTimestamp,ExecMainStartTimestampMonotonic,ExecMainStatus -- " + shellArgument(unit))
	props := map[string]string{}
	for line := range strings.SplitSeq(out.buf.String(), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok {
			props[k] = v
		}
	}
	load, active, sub := props["LoadState"], props["ActiveState"], props["SubState"]
	if load == "not-found" {
		return serviceState("MISSING")
	}
	if e != nil || load == "" || active == "" {
		return unknown
	}
	status := "UNKNOWN"
	switch {
	case active == "failed" || load == "error":
		status = "FAILED"
	case strings.HasPrefix(sub, "auto-restart"):
		status = "RESTARTING"
	case active == "active" || active == "reloading":
		status = "RUNNING"
	case active == "inactive" || active == "deactivating":
		status = "STOPPED"
	}
	token := props["InvocationID"]
	if strings.Trim(token, "0") == "" {
		token = props["ExecMainStartTimestampMonotonic"]
	}
	num := func(k string) *int {
		n, e := strconv.Atoi(props[k])
		if e != nil || n < 0 {
			return nil
		}
		return &n
	}
	return runtimeSummary([]observedInstance{{unit, unit, status, num("NRestarts"), optionalString(props["ExecMainStartTimestamp"]), optionalString(token), num("ExecMainStatus")}})
}
func readContainerStates(ctx context.Context, c *client.Client, sel selector, runtime string) runtimeReading {
	unknown := serviceState("UNKNOWN")
	inventory, e := c.ContainerList(ctx, client.ContainerListOptions{All: true})
	if e != nil {
		return unknown
	}
	instances := []observedInstance{}
	if len(inventory.Items) > 8192 {
		return unknown
	}
	for _, item := range inventory.Items {
		if len(item.Names) == 0 {
			continue
		}
		v := dockerinventory.Instance{Type: "DOCKER", Name: strings.TrimPrefix(item.Names[0], "/"), Runtime: item.Labels["io.veyops.service"], Project: item.Labels["com.docker.compose.project"], Service: item.Labels["com.docker.compose.service"]}
		if !runtimeMatch(v, sel, runtime) {
			continue
		}
		if !dockerinventory.ContainerID.MatchString(item.ID) || len(instances) >= 128 {
			return unknown
		}
		detail, e := c.ContainerInspect(ctx, item.ID, client.ContainerInspectOptions{})
		if e != nil {
			return unknown
		}
		d := detail.Container
		if d.ID != item.ID || strings.TrimPrefix(d.Name, "/") != v.Name || d.State == nil {
			return unknown
		}
		st := d.State
		state := "UNKNOWN"
		switch {
		case st.Status == "restarting":
			state = "RESTARTING"
		case st.Status == "dead" || st.Health != nil && st.Health.Status == "unhealthy" || st.Status == "exited" && st.ExitCode != 0:
			state = "FAILED"
		case st.Status == "running":
			state = "RUNNING"
		case slices.Contains([]string{"created", "paused", "exited", "removing"}, string(st.Status)):
			state = "STOPPED"
		}
		start := optionalString(st.StartedAt)
		if strings.HasPrefix(st.StartedAt, "0001-") {
			start = nil
		}
		instances = append(instances, observedInstance{d.ID, v.Name, state, &d.RestartCount, start, start, &st.ExitCode})
	}
	return runtimeSummary(instances)
}
func (q *request) readService(c serviceClaim) runtimeReading {
	failed := serviceState("UNREACHABLE")
	unknown := serviceState("UNKNOWN")
	if c.target.ID == "" {
		return failed
	}
	ctx, cancel := context.WithTimeout(q.Context(), 12*time.Second)
	defer cancel()
	release, e := q.api.Connections.Acquire(ctx, net.JoinHostPort(c.target.Host, strconv.Itoa(c.target.Port)), false)
	if e != nil {
		return unknown
	}
	defer release()
	var result runtimeReading
	e = q.withDockerSSH(ctx, c.target, func(ssh *transport.SSHClient) error {
		stop := context.AfterFunc(ctx, func() { ssh.Close() })
		defer stop()
		if c.kind == "SYSTEMD" {
			unit := c.sel.Unit
			if c.sel.Kind == "RUNTIME_NAME" {
				unit = c.runtime + ".service"
			}
			result = readUnitState(ssh, unit)
			return nil
		}
		engine, e := dockerendpoint.Open(c.target.Socket, ssh.DialContext)
		if e != nil {
			result = unknown
			return nil
		}
		defer engine.Close()
		result = readContainerStates(ctx, engine, c.sel, c.runtime)
		return nil
	})
	if e != nil {
		var p *problem
		if errors.As(e, &p) {
			return unknown
		}
		return failed
	}
	return result
}
