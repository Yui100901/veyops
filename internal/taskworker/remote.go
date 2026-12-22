package taskworker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"regexp"
	"strconv"
	"sync"

	"github.com/Yui100901/veyops/internal/gitssh"
	"github.com/Yui100901/veyops/internal/secrets"
	"github.com/Yui100901/veyops/internal/transport"
	"golang.org/x/crypto/ssh"
)

type Execute func(context.Context, Target, string, func([]byte) error, func(context.Context) error) Result

var assignments = regexp.MustCompile(`(?i)((?:password|api[_-]?key|access[_-]?token|secret)\s*[=:]\s*)\S+`)
var overBudget = errors.New("remote output limit exceeded")

type sink struct {
	mu   sync.Mutex
	size int
	err  error
	emit func([]byte) error
}

func (s *sink) output(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = s.emit(p)
	}
	return s.err
}

// Buffer the suffix of a potential secret across SSH packets. Each stream has
// independent state; the shared sink bounds total output across both streams.
var terminalPrompt = regexp.MustCompile(`^[\p{L}\p{N} _./()-]{1,120}[:?] ?$`)

type redactor struct {
	interactive   bool
	shown         int
	mu            sync.Mutex
	patterns      [][]byte
	pending, line []byte
	out           *sink
}

func (r *redactor) flushLine() error {
	if len(r.line) == 0 {
		return nil
	}
	p := assignments.ReplaceAll(r.line, []byte("\u0024{1}[REDACTED]"))
	r.line = nil
	return r.remainder(p)
}
func (r *redactor) remainder(p []byte) error {
	start := min(r.shown, len(p))
	r.shown = 0
	return r.out.output(p[start:])
}
func (r *redactor) consume(b []byte) error {
	r.line = append(r.line, b...)
	if end := bytes.LastIndexByte(r.line, '\n'); end >= 0 {
		clean := assignments.ReplaceAll(r.line[:end+1], []byte("${1}[REDACTED]"))
		if e := r.remainder(clean); e != nil {
			return e
		}
		r.line = bytes.Clone(r.line[end+1:])
	}
	// A PTY commonly prints its input prompt without a newline. Retain the
	// prefix for assignment redaction when the answer/next packet arrives.
	if r.interactive && len(r.line) > r.shown && terminalPrompt.Match(r.line) {
		if e := r.out.output(r.line[r.shown:]); e != nil {
			return e
		}
		r.shown = len(r.line)
	}
	return nil
}
func (r *redactor) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.out.mu.Lock()
	r.out.size += len(p)
	tooLarge := r.out.size > 5<<20
	r.out.mu.Unlock()
	if tooLarge {
		return 0, overBudget
	}
	data := append(r.pending, p...)
	r.pending = nil
	var clean bytes.Buffer
	for i := 0; i < len(data); {
		match := false
		for _, pat := range r.patterns {
			if bytes.HasPrefix(data[i:], pat) {
				clean.WriteString("[REDACTED]")
				i += len(pat)
				match = true
				break
			}
			if bytes.HasPrefix(pat, data[i:]) {
				r.pending = bytes.Clone(data[i:])
				i = len(data)
				match = true
				break
			}
		}
		if !match {
			clean.WriteByte(data[i])
			i++
		}
	}
	if e := r.consume(clean.Bytes()); e != nil {
		return 0, e
	}
	return len(p), nil
}
func (r *redactor) close() error {
	if len(r.pending) > 0 {
		r.line = append(r.line, []byte("[REDACTED]")...)
	}
	return r.flushLine()
}

func failed(phase, msg string) Result { return Result{Status: "FAILED", Phase: phase, Message: msg} }
func uncertain(msg string) Result {
	return Result{Status: "NEEDS_ATTENTION", Phase: "DISPATCHED", Message: msg}
}
func cancelled(ctx context.Context, phase string) Result {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return Result{Status: "TIMED_OUT", Phase: phase, Message: "执行超时"}
	}
	return Result{Status: "CANCELLED", Phase: phase, Message: "任务已取消"}
}
func SSH(q *Queue, v *secrets.Vault) Execute {
	return func(ctx context.Context, t Target, command string, emit func([]byte) error, check func(context.Context) error) Result {
		return sshRun(ctx, q, v, t, command, nil, emit, check, nil)
	}
}

type writeFunc func([]byte) error

func (f writeFunc) Write(p []byte) (int, error) {
	if e := f(p); e != nil {
		return 0, e
	}
	return len(p), nil
}
func sshRun(ctx context.Context, q *Queue, v *secrets.Vault, t Target, command string, privateInput []byte, emit func([]byte) error, check func(context.Context) error, interactive interaction) Result {
	return sshRunWithSecrets(ctx, q, v, t, command, privateInput, emit, check, interactive, nil)
}
func sshRunWithSecrets(ctx context.Context, q *Queue, v *secrets.Vault, t Target, command string, privateInput []byte, emit func([]byte) error, check func(context.Context) error, interactive interaction, values map[string]string) Result {
	var input io.Reader
	if privateInput != nil {
		input = bytes.NewReader(privateInput)
	}
	return sshInput(ctx, q, v, t, command, input, emit, check, interactive, values)
}
func sshInput(ctx context.Context, q *Queue, v *secrets.Vault, t Target, command string, privateInput io.Reader, emit func([]byte) error, check func(context.Context) error, interactive interaction, values map[string]string) Result {
	return sshInputWithGit(ctx, q, v, t, command, privateInput, emit, check, interactive, values, nil)
}

func sshInputWithGit(ctx context.Context, q *Queue, v *secrets.Vault, t Target, command string, privateInput io.Reader, emit func([]byte) error, check func(context.Context) error, interactive interaction, values map[string]string, id *gitssh.Identity) Result {
	cred, e := q.credential(ctx, t, v)
	if e != nil {
		return failed("AUTHENTICATION", "主机身份或凭据已变化")
	}
	client, phase, e := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, cred)
	if e != nil {
		if ctx.Err() != nil {
			return cancelled(ctx, phase)
		}
		return failed(phase, e.Error())
	}
	defer client.Close()
	s, e := client.NewSession()
	if e != nil {
		return failed("CONNECTION", "不能打开 SSH 通道")
	}
	defer s.Close()
	var finishOutput func() error
	var streams []*redactor
	var input io.WriteCloser
	if privateInput != nil && values == nil {
		s.Stdin = privateInput
		s.Stdout = abortWriter{writeFunc(emit), client}
		s.Stderr = io.Discard
		finishOutput = func() error { return nil }
	} else {
		output := &sink{emit: emit}
		if privateInput != nil {
			s.Stdin = privateInput
		}
		for key, value := range values {
			cred["graph:"+key] = value
		}
		pats := secrets.RedactionPatterns(cred)
		out, errout := &redactor{out: output, patterns: pats, interactive: interactive != nil}, &redactor{out: output, patterns: pats, interactive: interactive != nil}
		streams = []*redactor{out, errout}
		s.Stdout = abortWriter{out, client}
		s.Stderr = abortWriter{errout, client}
		finishOutput = func() error { return errors.Join(out.close(), errout.close()) }
	}

	if interactive != nil {
		if e = s.RequestPty("dumb", 24, 80, ssh.TerminalModes{ssh.ECHO: 0}); e != nil {
			return failed("CONNECTION", "无法打开 SSH 终端")
		}
		input, e = s.StdinPipe()
		if e != nil {
			return failed("CONNECTION", "无法打开 SSH 输入")
		}
		command = "stty -echo 2>/dev/null || true\n" + command
	}
	// Recheck after authentication. A rotation during the handshake invalidates dispatch.
	if _, e = q.credential(ctx, t, v); e != nil {
		return failed("AUTHENTICATION", "SSH 配置或凭据已失效")
	}
	if ctx.Err() != nil {
		return cancelled(ctx, "CONNECTION")
	}
	if e = check(ctx); e != nil {
		return failed("", "任务租约或权限已变化")
	}
	if id != nil {
		if !id.Allows(t.ID) || privateInput == nil || interactive != nil || values != nil {
			return failed("AUTHENTICATION", "Git SSH 目标授权无效")
		}
		release, err := client.Git.Attach(client.Client, s, id)
		if err != nil {
			return failed("AUTHENTICATION", err.Error())
		}
		defer release()
		if e = check(ctx); e != nil {
			return failed("", "Git SSH 授权或任务租约已变化")
		}
	}
	if e = s.Start(command); e != nil {
		return uncertain("命令发送未获确认，请核查远端")
	}
	var inputDone chan error
	inputCtx, stopInput := context.WithCancel(ctx)
	defer stopInput()
	if interactive != nil {
		inputDone = make(chan error, 1)
		go func() {
			e := interactive(inputCtx, func(line string) error { return submitLine(input, streams, line) })
			if e != nil && inputCtx.Err() == nil {
				client.Close()
			}
			inputDone <- e
		}()
	}
	e = s.Wait()
	stopInput()
	if inputDone != nil {
		input.Close()
		ie := <-inputDone
		if ie != nil && !errors.Is(ie, context.Canceled) && ctx.Err() == nil {
			return uncertain("交互输入中断，请核查远端")
		}
	}
	if err := finishOutput(); err != nil {
		return uncertain("日志写入中断，请核查远端")
	}
	if ctx.Err() != nil {
		return cancelled(ctx, "DISPATCHED")
	}
	if e == nil {
		return success()
	}
	var exit *ssh.ExitError
	if errors.As(e, &exit) && exit.ExitStatus() >= 0 {
		v := exit.ExitStatus()
		return Result{Status: "FAILED", Phase: "DISPATCHED", Exit: &v, Message: "远端命令返回非零退出码"}
	}
	return uncertain("SSH 连接中断，未收到退出回执")
}

type abortWriter struct {
	w io.Writer
	c io.Closer
}

func (w abortWriter) Write(b []byte) (int, error) {
	n, e := w.w.Write(b)
	if e != nil {
		w.c.Close()
	}
	return n, e
}
