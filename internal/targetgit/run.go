// Package targetgit resolves and materializes commits using Git on a pinned SSH host.
package targetgit

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"github.com/Yui100901/veyops/internal/transport"
	"io"
	"net"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

//go:embed git.sh
var script string
var sha = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")
var stage = regexp.MustCompile(`/\.runs/[0-9a-f-]{36}/checkout-[0-9a-f-]{36}$`)

type input struct {
	Target struct {
		Host, Username, HostKeyFingerprint string
		Port                               int
	}
	Credential                                                                   map[string]string
	URL, Username, Password, Action, Mode, Selected, EventRef, EventSHA, Staging string
	Full                                                                         bool
}
type receipt struct {
	CommitSHA   string `json:"commitSha"`
	Branch      string `json:"branch,omitempty"`
	Tag         string `json:"tag,omitempty"`
	EventPinned bool   `json:"eventPinned,omitempty"`
	Shallow     bool   `json:"shallow"`
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func Run(ctx context.Context, in io.Reader, out io.Writer) error {
	var p input
	if e := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&p); e != nil {
		return errors.New("无效的目标 Git 请求")
	}
	u, e := url.Parse(p.URL)
	if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return errors.New("无效的仓库地址")
	}
	for _, s := range []string{p.URL, p.Username, p.Password, p.Selected, p.EventRef, p.EventSHA, p.Staging} {
		if strings.ContainsAny(s, "\r\n\x00") {
			return errors.New("无效的目标 Git 参数")
		}
	}
	if (p.Mode != "BRANCH" && p.Mode != "TAG" && p.Mode != "COMMIT") || (p.Mode == "COMMIT" && !sha.MatchString(p.Selected)) || (p.EventSHA != "" && !sha.MatchString(p.EventSHA)) {
		return errors.New("无效的 Git 引用")
	}
	if p.Action != "resolve" && (p.Action != "checkout" || p.Mode != "COMMIT" || !path.IsAbs(p.Staging) || path.Clean(p.Staging) != p.Staging || !stage.MatchString(p.Staging)) {
		return errors.New("无效的检出位置")
	}
	t := p.Target
	c, _, e := transport.Dial(ctx, transport.Endpoint{Address: net.JoinHostPort(t.Host, strconv.Itoa(t.Port)), User: t.Username, Fingerprint: t.HostKeyFingerprint}, p.Credential)
	if e != nil {
		return e
	}
	defer c.Close()
	s, e := c.NewSession()
	if e != nil {
		return errors.New("不能打开目标 Git 会话")
	}
	defer s.Close()
	s.Stdin = strings.NewReader(p.Username + "\n" + p.Password + "\n")
	r, e := s.StdoutPipe()
	if e != nil {
		return e
	}
	depth := "shallow"
	if p.Full {
		depth = "full"
	}
	argv := []string{"timeout", "290", "sh", "-c", script, "veyops-target-git", p.Action, p.URL, p.Mode, p.Selected, p.EventRef, p.EventSHA, p.Staging, depth}
	for i := range argv {
		argv[i] = quote(argv[i])
	}
	if e = s.Start(strings.Join(argv, " ")); e != nil {
		return errors.New("目标 Git 未启动")
	}
	b, e := io.ReadAll(io.LimitReader(r, 16385))
	if e != nil || len(b) > 16384 {
		return errors.New("目标 Git 回执超限")
	}
	if e = s.Wait(); e != nil {
		return errors.New("目标服务器无法读取仓库或固定提交")
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 5 || !sha.MatchString(lines[0]) || (p.Mode == "COMMIT" && p.Selected != lines[0]) {
		return errors.New("目标 Git 回执无效")
	}
	return json.NewEncoder(out).Encode(receipt{lines[0], lines[1], lines[2], lines[3] == "true", lines[4] == "true"})
}
