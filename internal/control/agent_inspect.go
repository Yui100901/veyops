package control

import (
	"context"
	_ "embed"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/moby/moby/client"
)

const inspectTool = "inspect_servers"

//go:embed agent_inspect.sh
var agentInspectionScript string

var agentVersion = regexp.MustCompile(`^v?[0-9]{1,6}(?:\.[0-9]{1,6}){1,3}$`)

func agentInspectionSchema() object {
	return object{"type": "function", "function": object{
		"name": inspectTool, "description": "只读巡检指定服务器的系统、磁盘、包管理器、构建工具和 Docker 引擎，一次至多 10 台。不安装或修改组件。",
		"parameters": object{"type": "object", "additionalProperties": false,
			"properties": object{"serverIds": object{"type": "array", "items": object{"type": "string"}, "minItems": 1, "maxItems": 10, "uniqueItems": true}},
			"required":   []string{"serverIds"}},
	}}
}

// Only fixed facts leave the host adapter. Never forward arbitrary stdout,
// stderr, SSH errors, the daemon's ID or the raw Docker info response.
func agentHostFacts(text string) object {
	facts := object{}
	for line := range strings.SplitSeq(text, "\n") {
		key, v, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if !ok {
			continue
		}
		valid := false
		switch key {
		case "probeComplete":
			valid = v == "1"
		case "uid", "diskTotalKiB", "diskUsedKiB", "freeKiB", "diskUsePercent":
			_, err := strconv.ParseUint(v, 10, 53)
			valid = err == nil
		case "os":
			valid = slices.Contains([]string{"debian", "ubuntu", "alpine", "arch", "centos", "fedora", "rhel", "ol", "opensuse", "opensuse-leap", "opensuse-tumbleweed", "sles", "linuxmint", "manjaro", "rocky", "almalinux"}, v)
		case "init":
			valid = slices.Contains([]string{"systemd", "init", "openrc", "tini"}, v)
		case "apt-get", "dnf", "yum", "zypper", "apk", "pacman", "systemctl", "git", "curl", "docker", "node", "npm", "corepack", "nginx", "java", "go", "rustc", "python3", "compose", "nginxActive":
			valid = v == "available"
		case "packageActivity":
			valid = v == "busy"
		case "nodeVersion", "npmVersion":
			valid = agentVersion.MatchString(v)
		}
		if valid {
			if _, seen := facts[key]; seen {
				return nil
			}
			facts[key] = v
		}
	}
	if facts["probeComplete"] != "1" {
		return nil
	}
	return facts
}

func (q *request) inspectAgentHost(t sshTarget) object {
	ctx, cancel := context.WithTimeout(q.Context(), 18*time.Second)
	defer cancel()
	report := object{"serverId": t.ID, "name": t.Name, "status": "UNAVAILABLE", "facts": object{}}
	release, err := q.api.Connections.Acquire(ctx, net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return report
	}
	defer release()
	_ = q.withDockerSSH(ctx, t, func(ssh *transport.SSHClient) error {
		var facts object
		if session, err := ssh.NewSession(); err == nil {
			var output probeOutput
			session.Stdout, session.Stderr = &output, io.Discard
			if session.Run(agentInspectionScript) == nil && !output.overflow {
				facts = agentHostFacts(output.String())
			}
			session.Close()
		}
		hostOK := facts != nil
		if !hostOK {
			facts = object{}
		}
		facts["dockerDaemon"] = "unknown"
		engineCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		if engine, err := dockerendpoint.OpenTimeout(t.Socket, ssh.DialContext, 5*time.Second); err == nil {
			defer engine.Close()
			if info, err := engine.Info(engineCtx, client.InfoOptions{}); err == nil && info.Info.ID != "" {
				facts["dockerDaemon"] = "available"
				if agentVersion.MatchString(info.Info.ServerVersion) {
					facts["dockerVersion"] = info.Info.ServerVersion
				}
			}
		}
		report["facts"] = facts
		engineOK := facts["dockerDaemon"] == "available"
		if hostOK && engineOK {
			report["status"] = "OK"
		} else if hostOK || engineOK {
			report["status"] = "PARTIAL"
		}
		return nil
	})
	return report
}

func (turn *chatTurn) inspectionTargets(q *request, args object) ([]sshTarget, error) {
	ids, err := fileIDs(args["serverIds"], false)
	if err != nil || len(ids) > 10 || !known(args, "serverIds") {
		return nil, reject(400, "请选择 1 至 10 个不同的服务器")
	}
	switch field(turn.page, "kind") {
	case "":
	case "COMMAND_TARGETS":
		for _, id := range ids {
			if !slices.Contains(items(turn.page["serverIds"]), any(id)) {
				return nil, reject(403, "巡检目标超出当前选择范围")
			}
		}
	default:
		return nil, reject(403, "当前页面不允许服务器巡检")
	}
	if err := q.conversationReadAccess(inspectTool, turn.project, ids, nil); err != nil {
		return nil, err
	}
	return q.sshTargets(ids)
}

func (turn *chatTurn) inspectServers(q *request, args object) (any, error) {
	lookup := func(r *request) (any, error) { return turn.inspectionTargets(r, args) }
	raw, err := turn.read(q, lookup)
	if err != nil {
		return nil, err
	}
	hosts := raw.([]sshTarget)
	results := make([]object, len(hosts))
	recheck := func() error {
		current, err := turn.read(q, lookup)
		if err != nil {
			return err
		}
		if !slices.Equal(hosts, current.([]sshTarget)) {
			return reject(409, "巡检期间服务器或凭据发生变化")
		}
		return nil
	}
	r := *q
	r.sshGuard = recheck
	for i := 0; i < len(hosts); i += 4 {
		var group sync.WaitGroup
		for j := i; j < min(i+4, len(hosts)); j++ {
			group.Go(func() { results[j] = r.inspectAgentHost(hosts[j]) })
		}
		group.Wait()
		if err := recheck(); err != nil {
			return nil, err
		}
	}
	return results, nil
}
