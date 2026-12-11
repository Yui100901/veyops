// Package workspaceexec runs an authorized graph step on its selected execution host.
package workspaceexec

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/transport"
	"golang.org/x/crypto/ssh"
)

type target struct {
	Host, Username, HostKeyFingerprint string
	Port                               int
}
type request struct {
	Timeout          int
	Target           *target
	Credential       map[string]string
	Command, Exports string
	Container        *containerJob
}
type message struct {
	Stream    string `json:"stream,omitempty"`
	Data      []byte `json:"data,omitempty"`
	Code      *int   `json:"code,omitempty"`
	Error     string `json:"error,omitempty"`
	Uncertain bool   `json:"uncertain,omitempty"`
}
type output struct {
	mu     sync.Mutex
	enc    *json.Encoder
	bytes  int
	cancel context.CancelFunc
}
type stream struct {
	o    *output
	name string
}

func (s stream) Write(b []byte) (int, error) {
	o := s.o
	o.mu.Lock()
	defer o.mu.Unlock()
	o.bytes += len(b)
	if o.bytes > 5<<20 {
		o.cancel()
		return 0, errors.New("执行输出超过 5 MiB 限制")
	}
	if err := o.enc.Encode(message{Stream: s.name, Data: b}); err != nil {
		o.cancel()
		return 0, err
	}
	return len(b), nil
}
func Run(parent context.Context, in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(io.LimitReader(in, 8<<20))
	var p request
	if dec.Decode(&p) != nil || p.Timeout < 1 || p.Timeout > 7200 || (p.Target == nil) == (p.Container == nil) {
		return errors.New("工作区执行请求无效")
	}
	ctx, stop := context.WithTimeout(parent, time.Duration(p.Timeout)*time.Second)
	defer stop()
	// The parent keeps stdin open; cancellation or loss of the parent ends the step.
	go func() { var cancel struct{}; _ = dec.Decode(&cancel); stop() }()
	enc := json.NewEncoder(out)
	logs := output{enc: enc, cancel: stop}
	var code int
	var uncertain bool
	var err error
	if p.Target != nil {
		code, uncertain, err = remote(ctx, p, &logs)
	} else {
		code, err = local(ctx, p.Container, &logs)
	}
	if err != nil {
		return enc.Encode(message{Error: err.Error(), Uncertain: uncertain})
	}
	return enc.Encode(message{Code: &code})
}
func remote(ctx context.Context, p request, logs *output) (int, bool, error) {
	t := p.Target
	c, _, err := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, p.Credential)
	if err != nil {
		return 0, false, err
	}
	defer c.Close()
	s, err := c.NewSession()
	if err != nil {
		return 0, false, errors.New("无法打开工作区 SSH 会话")
	}
	defer s.Close()
	s.Stdin = strings.NewReader(p.Exports)
	s.Stdout = stream{logs, "stdout"}
	s.Stderr = stream{logs, "stderr"}
	// Keep a deadline on the host even if the SSH connection disappears.
	script := "'" + strings.ReplaceAll(p.Command, "'", `'"'"'`) + "'"
	launch := ". /dev/stdin || exit $?\nexec timeout -k 5 " + strconv.Itoa(p.Timeout) + " sh -c " + script
	if err = s.Start(launch); err != nil {
		return 0, true, errors.New("目标脚本启动未获确认")
	}
	err = s.Wait()
	if err == nil {
		return 0, false, nil
	}
	var exit *ssh.ExitError
	if errors.As(err, &exit) && exit.Signal() == "" && exit.ExitStatus() >= 0 {
		return exit.ExitStatus(), false, nil
	}
	return 0, true, errors.New("目标脚本没有返回退出状态，请核对执行结果")
}
