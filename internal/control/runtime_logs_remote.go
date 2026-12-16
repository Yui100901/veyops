package control

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/transport"
	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// A single socket binds the daemon identity to the inspect, logs or action request.
// A reconnect could otherwise silently move the request to a replaced daemon.
func (q *request) runtimeDocker(t sshTarget, failure string, read func(*client.Client, string) error) error {
	return q.runtimeDockerTimeout(t, failure, 15*time.Second, read)
}

func (q *request) runtimeDockerTimeout(t sshTarget, failure string, timeout time.Duration, read func(*client.Client, string) error) error {
	ctx := q.Context()
	err := q.withDockerSocket(ctx, t, func(dial dockerendpoint.Dial) error {
		var used atomic.Bool
		engine, err := dockerendpoint.OpenTimeout(t.Socket, func(ctx context.Context, network, addr string) (net.Conn, error) {
			if used.Swap(true) {
				return nil, errors.New("Docker connection changed")
			}
			return dial(ctx, network, addr)
		}, timeout)
		if err != nil {
			return err
		}
		defer engine.Close()
		info, err := engine.Info(ctx, client.InfoOptions{})
		if err != nil {
			return err
		}
		if info.Info.ID == "" {
			return reject(502, "Docker Engine 未返回有效的探测响应")
		}
		return read(engine, info.Info.ID)
	})
	if err == nil {
		return nil
	}
	var p *problem
	if errors.As(err, &p) {
		return p
	}
	if data := reportFailure(t.ID, err); data["errorCode"] != "UNAVAILABLE" {
		failure = field(data, "error")
	}
	return reject(502, failure)
}

const missingRuntime = "服务器上未找到该实例，请刷新清单"

func inspectLogContainer(ctx context.Context, engine *client.Client, daemon, id string) (runtimeLogIdentity, error) {
	item, err := engine.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return runtimeLogIdentity{}, reject(404, missingRuntime)
	}
	if err != nil {
		return runtimeLogIdentity{}, err
	}
	v := item.Container
	if v.ID != id {
		return runtimeLogIdentity{}, reject(404, "容器身份已改变")
	}
	if v.Config == nil || v.Name == "" {
		return runtimeLogIdentity{}, reject(502, "无法核验 Docker 实例")
	}
	labels := v.Config.Labels
	itemID := runtimeLogIdentity{Kind: "DOCKER", ID: id, Name: strings.TrimPrefix(v.Name, "/"), Engine: daemon, TTY: v.Config.Tty,
		Recreation: labels["io.veyops.recreation"],
		Project:    labels["com.docker.compose.project"], Service: labels["com.docker.compose.service"], Runtime: labels["io.veyops.service"]}
	if v.HostConfig != nil {
		itemID.Driver = v.HostConfig.LogConfig.Type
	}
	if v.State != nil {
		itemID.State = string(v.State.Status)
	}
	return itemID, nil
}

func (q *request) runtimeLogInstance(t sshTarget, kind, id string) (runtimeLogIdentity, error) {
	var item runtimeLogIdentity
	if kind == "DOCKER" {
		err := q.runtimeDocker(t, "无法核验 Docker 实例", func(engine *client.Client, daemon string) error {
			var err error
			item, err = inspectLogContainer(q.Context(), engine, daemon, id)
			return err
		})
		return item, err
	}
	state, err := q.runtimeJournal(t, logUnitCommand(id), false)
	if err != nil {
		return item, err
	}
	props := map[string]string{}
	for _, line := range strings.Split(state, "\n") {
		k, v, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if ok {
			props[k] = v
		}
	}
	token := props["InvocationID"]
	if props["LoadState"] == "" || len(state) > 2048 || strings.ContainsRune(state, 0) || (token != "" && !logInvocation.MatchString(token)) {
		return item, reject(502, "服务器返回的实例信息无效")
	}
	if props["LoadState"] == "not-found" || props["Id"] != id {
		return item, reject(404, missingRuntime)
	}
	if props["ActiveState"] == "inactive" || strings.Trim(token, "0") == "" {
		token = ""
	}
	return runtimeLogIdentity{Kind: kind, Name: id, ID: id, Invocation: token, JournalState: strings.TrimRight(state, "\n")}, nil
}

func (q *request) readRuntimeLog(t sshTarget, item runtimeLogIdentity, limit int, patterns [][]byte) ([]string, error) {
	if item.Kind == "SYSTEMD" {
		cmd := "journalctl --system --no-pager --output=short-iso --lines=" + strconv.Itoa(limit) + " --unit=" + shellArgument(item.ID)
		if item.Invocation != "" {
			cmd += " _SYSTEMD_INVOCATION_ID=" + shellArgument(item.Invocation)
		}
		// Inactive units can start mid-read even when they had no InvocationID.
		cmd += " || exit $?\ncurrent=\"$(" + logUnitCommand(item.ID) + ")\" || exit $?\n" +
			"[ \"$current\" = " + shellArgument(item.JournalState) + " ] || { echo VEYOPS_RUNTIME_UNIT_CHANGED >&2; exit 1; }"
		raw, err := q.runtimeJournal(t, cmd, true)
		if err != nil {
			return nil, err
		}
		clean := strings.ReplaceAll(redactLogText(raw, patterns), "\r\n", "\n")
		lines := strings.Split(clean, "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) == 1 && lines[0] == "-- No entries --" {
			return []string{}, nil
		}
		result := []string{}
		for _, line := range lines[max(0, len(lines)-limit):] {
			result = append(result, boundedRuntimeLine(line))
		}
		return result, nil
	}
	if item.Driver == "none" {
		return nil, reject(502, "容器配置的日志驱动不支持读取日志")
	}
	lines := []string{}
	err := q.runtimeDocker(t, "无法读取 Docker 日志，请核对日志驱动和权限", func(engine *client.Client, daemon string) error {
		if daemon != item.Engine {
			return reject(409, "Docker 引擎已变化，请刷新实例清单")
		}
		// A rename may change the associations and hence the redaction set.
		current, err := inspectLogContainer(q.Context(), engine, daemon, item.ID)
		if err != nil {
			return err
		}
		if current != item {
			return reject(409, "读取期间服务实例已改变，请刷新后重试")
		}
		body, err := engine.ContainerLogs(q.Context(), item.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Timestamps: true, Tail: strconv.Itoa(limit)})
		if err != nil {
			return err
		}
		defer body.Close()
		total := 0
		return scanDockerLogs(body, item.TTY, func(stream, line string) (bool, error) {
			total += len(line) + 1
			if total > logBudget {
				return false, tooMuchLog
			}
			line = redactLogText(line, patterns)
			if stream != "combined" {
				line = "[" + stream + "] " + line
			}
			lines = append(lines, boundedRuntimeLine(line))
			return len(lines) == limit, nil
		})
	})
	return lines, err
}

func boundedRuntimeLine(s string) string {
	// The browser and original endpoint measure the per-line limit in UTF-16.
	units := 0
	for pos, r := range s {
		units++
		if r > 0xffff {
			units++
		}
		if units > 8192 {
			return s[:pos] + "…"
		}
	}
	// Don't keep a full journal response alive for one short line.
	return strings.Clone(s)
}

var (
	logInvocation = regexp.MustCompile("^[a-f0-9]{32}$")
	missingUnit   = regexp.MustCompile("(?i)unit .+ (?:could not be found|not found)|no such unit")
	journalDenied = regexp.MustCompile("(?i)permission denied|not seeing messages|no journal files were (?:opened|found)")
)

func logUnitCommand(id string) string {
	return "systemctl show --property=Id,LoadState,ActiveState,InvocationID,StateChangeTimestampMonotonic -- " + shellArgument(id)
}

func (q *request) runtimeJournal(t sshTarget, script string, logs bool) (string, error) {
	release, err := q.api.Connections.Acquire(q.Context(), net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), false)
	if err != nil {
		return "", reject(502, "无法连接 SSH 主机")
	}
	defer release()
	out, diag := logBuffer{max: logBudget}, logBuffer{max: 8192}
	if !logs {
		out.max = 2048
	}
	err = q.withDockerSSH(q.Context(), t, func(conn *transport.SSHClient) error {
		session, err := conn.NewSession()
		if err != nil {
			return err
		}
		defer session.Close()
		session.Stdout, session.Stderr = &out, &diag
		return session.Run("sh -c " + shellArgument("export LC_ALL=C SYSTEMD_COLORS=0\n"+script))
	})
	if !logs && err != nil && missingUnit.Match(diag.b.Bytes()) {
		return "", reject(404, missingRuntime)
	}
	if logs && strings.Contains("\n"+diag.b.String()+"\n", "\nVEYOPS_RUNTIME_UNIT_CHANGED\n") {
		return "", reject(409, "读取期间服务实例已改变，请刷新后重试")
	}
	if logs && journalDenied.Match(diag.b.Bytes()) {
		return "", reject(502, "无法访问系统日志，请核对 journal 存储和读取权限")
	}
	if err != nil {
		failure := "无法核验实例"
		if logs {
			failure = "无法读取实例日志"
		}
		return "", reject(502, failure+"，请检查 SSH 连接、主机指纹和账号权限")
	}
	return out.b.String(), nil
}
