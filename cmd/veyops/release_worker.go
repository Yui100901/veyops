package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/deliveryexec"
	"github.com/Yui100901/veyops/internal/dockerendpoint"
	"github.com/Yui100901/veyops/internal/release"
	"github.com/Yui100901/veyops/internal/transport"
	moby "github.com/moby/moby/client"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type workerInput struct {
	URL     string
	Seconds int
	Target  struct {
		Host, Username, HostKeyFingerprint, DockerSocketPath string
		Port                                                 int
	}
	File       struct{ Root, Owner string }
	Credential map[string]string
	Binding    deliveryexec.Binding
	Runtime    deliveryexec.RuntimeRequest
}
type workerResult struct {
	Value     any    `json:"value,omitempty"`
	Error     string `json:"error,omitempty"`
	Uncertain bool   `json:"uncertain,omitempty"`
}

func runReleaseWorker(ctx context.Context, mode string, in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(io.LimitReader(in, 16<<20))
	enc := json.NewEncoder(out)
	switch mode {
	case "lock-plan":
		var p release.LockRequest
		if err := dec.Decode(&p); err != nil {
			return errors.New("发布锁请求无效")
		}
		plan, err := release.PlanLock(p)
		if err != nil {
			return enc.Encode(workerResult{Error: "发布锁请求无效"})
		}
		return enc.Encode(workerResult{Value: plan})
	case "gate":
		var p deliveryexec.GateRequest
		if e := dec.Decode(&p); e != nil {
			return errors.New("审批请求无效")
		}
		v, e := deliveryexec.DecideGate(p)
		if e != nil {
			return enc.Encode(workerResult{Error: e.Error()})
		}
		return enc.Encode(workerResult{Value: v})
	case "profile":
		var p deliveryexec.ProfileInput
		if err := dec.Decode(&p); err != nil {
			return errors.New("执行图发布配置无效")
		}
		id, err := deliveryexec.PlanProfile(p)
		if err != nil {
			return enc.Encode(workerResult{Error: "执行图发布配置无效"})
		}
		return enc.Encode(workerResult{Value: id})
	case "scope":
		var p deliveryexec.GateUse
		if e := dec.Decode(&p); e != nil {
			return errors.New("审批范围无效")
		}
		if e := deliveryexec.CheckScope(p); e != nil {
			return enc.Encode(workerResult{Error: e.Error()})
		}
		return enc.Encode(workerResult{Value: true})
	case "policy":
		var p deliveryexec.Policy
		if err := dec.Decode(&p); err != nil {
			return errors.New("发布策略无效")
		}
		return enc.Encode(workerResult{Value: deliveryexec.EffectivePolicy(p)})
	case "target-check":
		var p deliveryexec.TargetCheck
		if err := dec.Decode(&p); err != nil {
			return errors.New("发布目标快照无效")
		}
		return enc.Encode(workerResult{Value: deliveryexec.CheckTargets(p)})
	case "observe":
		var p deliveryexec.Probe
		if e := dec.Decode(&p); e != nil {
			return errors.New("健康回执无效")
		}
		return enc.Encode(workerResult{Value: deliveryexec.Observe(p)})
	case "health":
		var p deliveryexec.HealthPlan
		if e := dec.Decode(&p); e != nil {
			return errors.New("健康检查计划无效")
		}
		return deliveryexec.Health(ctx, p, dec, out)
	case "compose", "compose-health", "http-health", "file-version", "runtime-version":
		var p workerInput
		if e := dec.Decode(&p); e != nil {
			return errors.New("发布请求无效")
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		// The parent keeps stdin open until completion. EOF fences an orphaned worker.
		go func() { var signal struct{ Cancel bool }; dec.Decode(&signal); cancel() }()
		dial := func(ctx context.Context) (*transport.SSHClient, error) {
			t := p.Target
			client, _, err := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, p.Credential)
			return client, err
		}
		if mode == "file-version" {
			check, stop := context.WithTimeout(ctx, 20*time.Second)
			defer stop()
			conn, err := dial(check)
			if err != nil {
				return enc.Encode(workerResult{Error: "无法连接发布目标"})
			}
			defer conn.Close()
			client, err := sftp.NewClient(conn.Client)
			if err != nil {
				return enc.Encode(workerResult{Error: "无法打开发布目标的 SFTP 会话"})
			}
			defer client.Close()
			version, err := release.Observe(client, p.File.Root, p.File.Owner)
			if err != nil {
				return enc.Encode(workerResult{Error: "缺少可验证的归属标记、当前链接或版本目录"})
			}
			return enc.Encode(workerResult{Value: version})
		}
		if mode == "http-health" {
			cmd, err := deliveryexec.HTTPProbe(p.URL, p.Seconds)
			if err != nil {
				return enc.Encode(workerResult{Error: err.Error()})
			}
			check, stop := context.WithTimeout(ctx, time.Duration(p.Seconds+5)*time.Second)
			defer stop()
			conn, err := dial(check)
			if err != nil {
				return enc.Encode(workerResult{Error: "无法连接健康探针目标"})
			}
			defer conn.Close()
			stopOnTimeout := context.AfterFunc(check, func() { _ = conn.Close() })
			defer stopOnTimeout()
			session, err := conn.NewSession()
			if err != nil {
				return enc.Encode(workerResult{Error: "无法启动 HTTP 健康探针"})
			}
			defer session.Close()
			var status limitedStatus
			session.Stdout = &status
			err = session.Run(cmd)
			if err != nil {
				var exit *ssh.ExitError
				if !errors.As(err, &exit) || exit.Signal() != "" || exit.ExitStatus() == 126 || exit.ExitStatus() == 127 {
					return enc.Encode(workerResult{Error: "HTTP 健康探针未正常退出"})
				}
				return enc.Encode(workerResult{Value: false})
			}
			code, e := strconv.Atoi(strings.TrimSpace(string(status)))
			if e != nil || code < 100 || code > 599 {
				return enc.Encode(workerResult{Error: "HTTP 健康探针回执无效"})
			}
			return enc.Encode(workerResult{Value: code >= 200 && code < 300})
		}
		connect := func(ctx context.Context, f func(*moby.Client) error) error {
			client, e := dial(ctx)
			if e != nil {
				return e
			}
			defer client.Close()
			c, e := dockerendpoint.Open(p.Target.DockerSocketPath, client.DialContext)
			if e != nil {
				return e
			}
			defer c.Close()
			return f(c)
		}
		if mode == "runtime-version" {
			check, stop := context.WithTimeout(ctx, 20*time.Second)
			defer stop()
			var evidence *deliveryexec.RuntimeEvidence
			err := connect(check, func(c *moby.Client) error {
				var err error
				evidence, err = deliveryexec.ReadRuntime(check, c, p.Runtime)
				return err
			})
			if err != nil {
				return enc.Encode(workerResult{Error: "无法核对 Docker 引擎身份或运行实例"})
			}
			return enc.Encode(workerResult{Value: evidence})
		}
		if mode == "compose-health" {
			var healthy bool
			e := connect(ctx, func(c *moby.Client) error {
				var err error
				healthy, err = deliveryexec.ComposeHealth(ctx, c, p.Binding)
				return err
			})
			if e != nil {
				return enc.Encode(workerResult{Error: "无法核对发布实例或 Docker 引擎身份"})
			}
			return enc.Encode(workerResult{Value: healthy})
		}
		if e := deliveryexec.Apply(ctx, p.Binding, connect); e != nil {
			var u deliveryexec.Uncertain
			if errors.As(e, &u) {
				return enc.Encode(workerResult{Error: u.Error(), Uncertain: true})
			}
			// Engine diagnostics can contain authored configuration. Keep them off the wire.
			return enc.Encode(workerResult{Error: "Compose 应用失败，请核对目标、固定镜像和容器状态"})
		}
		return enc.Encode(workerResult{Value: true})
	default:
		return fmt.Errorf("unknown release-worker operation")
	}
}

type limitedStatus []byte

func (s *limitedStatus) Write(b []byte) (int, error) {
	if len(*s)+len(b) > 8 {
		return 0, errors.New("HTTP 探针返回了无效状态")
	}
	*s = append(*s, b...)
	return len(b), nil
}
